using System;
using System.Collections.Generic;
using System.Threading;
using BepInEx.Logging;
using PlanetCrafterPlayerSync;

internal static partial class Program
{
    private const string RecipeInput = "45962 kW - 42190 kW = 3772 kW";
    private const string FirstRecipeOutput = "42190 kW / 45962 kW";
    private const string SecondRecipeOutput = "42190 / 45962 kW (3772 kW)";

    // Production uses the same program to format the string in the Unity
    // postfix. Testing the channel needs no game or Harmony installation.
    private sealed class TestHud
    {
        private LiveRecipeProgram program;

        internal bool Apply(LiveRecipe recipe)
        {
            var next = recipe.Compile(Utc());
            if (next == null) return false;
            program = next;
            return true;
        }

        internal string Output => program?.Current(Utc()) == true ? program.Format(RecipeInput) : RecipeInput;
        internal int Revision(long utc) => program?.Current(utc) == true ? program.Revision : 0;
        internal void Withdraw() => program = null;
    }

    private static RepairChannel.Command RecipeRequest(int revision, string output, long ttl = 60)
    {
        var recipe = new LiveRecipe
        {
            schema = 1, id = RepairChannel.HudRecipeId, revision = revision, expires = Utc() + ttl,
            target = LiveRecipe.HudTarget, version = LiveRecipe.HudVersion, sha256 = LiveRecipe.HudHash,
            hook = "hud.power", pattern = "{0} kW - {1} kW = {2} kW", guard = "0-1=2", output = output
        };
        return new RepairChannel.Command
        {
            id = new string((char)('1' + revision), 32), repairId = recipe.id, revision = revision, origin = "local",
            operation = "activate", expiresAt = Utc() + 35, recipe = recipe, recipeDigest = RepairChannel.RecipeDigest(recipe)
        };
    }

    private sealed class TestRecipeBroker
    {
        internal RepairChannel.Command Offered;
        internal ManualResetEventSlim ReleaseGrant;
        internal int Polls, Grants, Results, Active, RevokedThrough;
        internal string LastOutcome, LastDigest;

        internal string Exchange(string path, string payload, string credential, CancellationToken stop)
        {
            stop.ThrowIfCancellationRequested();
            if (path == RepairChannel.SessionPath)
                return SteamFriendProtocol.Encode(new RepairChannel.SessionReply
                {
                    schema = RepairChannel.Schema, session = Session, csrf = Credential,
                    recipeVersion = RepairChannel.RecipeProtocolVersion
                });
            if (path != RepairChannel.PollPath || credential != Credential)
                throw new InvalidOperationException("Wrong scoped recipe endpoint.");
            var f = SteamFriendProtocol.Decode<RepairChannel.PollForm>(payload);
            if (f.recipeVersion != RepairChannel.RecipeProtocolVersion)
                throw new InvalidOperationException("The bridge did not negotiate recipe support.");
            LastDigest = f.activeRecipeDigest;
            Volatile.Write(ref Active, f.activeRecipeRevision);
            var command = Volatile.Read(ref Offered);
            var reply = new RepairChannel.PollReply
            {
                schema = f.schema, session = f.session, nonce = f.nonce, bridgeNonce = f.bridgeNonce,
                generation = f.generation, sequence = f.sequence, role = f.role,
                catalogSha256 = f.catalogSha256, kitSha256 = f.kitSha256, command = command,
                revokeRecipeThrough = Volatile.Read(ref RevokedThrough)
            };
            if (f.intent == "approve" && command?.id == f.commandId)
            {
                Interlocked.Increment(ref Grants);
                ReleaseGrant?.Wait(stop);
                reply.grantId = command.id;
                reply.grantUntil = Utc() + 3;
            }
            if (f.intent == "result")
            {
                LastOutcome = f.outcome;
                reply.observedId = f.commandId;
                reply.observedIntent = f.intent;
                Interlocked.CompareExchange(ref Offered, null, command);
                reply.command = null;
                Interlocked.Increment(ref Results);
            }
            Interlocked.Increment(ref Polls);
            return SteamFriendProtocol.Encode(reply);
        }
    }

    private static void TestRecipeActivationLifecycle()
    {
        using var dir = new ScratchRoot();
        var broker = new TestRecipeBroker();
        var hud = new TestHud();
        using var channel = new RepairChannel(dir.Path, Session, new ManualLogSource(), broker.Exchange);
        channel.ConfigureRecipes(hud.Withdraw, hud.Revision);
        var snapshot = Snapshot("guest");
        snapshot.kit = new[] { new RepairChannel.Build
        {
            guid = LiveRecipe.HudTarget, version = LiveRecipe.HudVersion, sha256 = LiveRecipe.HudHash
        } };
        string Apply(RepairChannel.Command request) => channel.CommitRecipe(request, Utc(), hud.Apply) ? "applied" : "blocked";

        var wrong = RecipeRequest(1, "{1} kW / {0} kW");
        wrong.recipeDigest = new string('4', 64);
        Volatile.Write(ref broker.Offered, wrong);
        Pump(channel, snapshot, () => Volatile.Read(ref broker.Polls) > 0);
        channel.Tick(snapshot);
        Check(channel.Pending == null && hud.Output == RecipeInput, "A mismatched recipe digest was offered.");

        var first = RecipeRequest(1, "{1} kW / {0} kW");
        Volatile.Write(ref broker.Offered, first);
        Pump(channel, snapshot, () => channel.Pending != null);
        var old = channel.Pending;
        Check(hud.Output == RecipeInput && broker.Grants == 0, "An offered recipe changed the HUD before approval.");
        Check(channel.TryApprove(old, Apply) && hud.Output == RecipeInput, "Approving must wait for the scope-bound grant.");
        Pump(channel, snapshot, () => Volatile.Read(ref broker.Results) == 1);
        Check(hud.Output == FirstRecipeOutput && broker.LastOutcome == "applied" &&
            broker.Active == 1 && broker.LastDigest == first.recipeDigest,
            "One approved guest recipe should render and report its exact revision and digest.");

        var second = RecipeRequest(2, "{1} / {0} kW ({2} kW)");
        Volatile.Write(ref broker.Offered, second);
        Pump(channel, snapshot, () => channel.Pending?.revision == 2);
        Check(hud.Output == FirstRecipeOutput && !channel.TryApprove(old, Apply),
            "A newer offer withdrew the active recipe or admitted an old UI click.");
        Check(channel.TryApprove(channel.Pending, Apply), "The new revision could not be approved.");
        Pump(channel, snapshot, () => Volatile.Read(ref broker.Results) == 2);
        Check(hud.Output == SecondRecipeOutput && channel.CurrentRecipeRevision == 2,
            "The second verified revision did not replace the first in the same process.");
        Check(!channel.UndoRecipe(1) && channel.UndoRecipe(2) && hud.Output == RecipeInput,
            "Local Undo must target the active revision and restore the baseline.");

        using (var grant = new ManualResetEventSlim())
        {
            broker.ReleaseGrant = grant;
            Volatile.Write(ref broker.Offered, RecipeRequest(3, "{2} kW unused"));
            Pump(channel, snapshot, () => channel.Pending?.revision == 3);
            Check(channel.TryApprove(channel.Pending, Apply), "Fresh offer was not approved.");
            Pump(channel, snapshot, () => Volatile.Read(ref broker.Grants) == 3);
            channel.Tick(snapshot, authorize: false);
            Volatile.Write(ref broker.Offered, null);
            grant.Set();
            Pump(channel, snapshot, () => Volatile.Read(ref broker.Results) == 3, authorize: false);
            Check(hud.Output == RecipeInput && broker.LastOutcome == "blocked",
                "A grant issued during lost authorization changed the HUD.");
            broker.ReleaseGrant = null;
        }

        Volatile.Write(ref broker.Offered, RecipeRequest(4, "{2} kW unused", ttl: 5));
        Pump(channel, snapshot, () => channel.Pending?.revision == 4);
        Check(channel.TryApprove(channel.Pending, Apply), "Unexpired recipe was not approved.");
        Pump(channel, snapshot, () => Volatile.Read(ref broker.Results) == 4);
        Check(channel.CurrentRecipeRevision == 4 && hud.Output == "3772 kW unused", "Short-lived recipe did not apply.");
        Pump(channel, snapshot, () => channel.CurrentRecipeRevision == 0);
        Check(hud.Output == RecipeInput, "Expiry did not restore the baseline.");

        var revoked = RecipeRequest(5, "{2} kW unused");
        Volatile.Write(ref broker.Offered, revoked);
        Pump(channel, snapshot, () => channel.Pending?.revision == 5);
        Check(channel.TryApprove(channel.Pending, Apply), "Reviewed revision was not offered.");
        Pump(channel, snapshot, () => Volatile.Read(ref broker.Results) == 5);
        Volatile.Write(ref broker.RevokedThrough, 5);
        Volatile.Write(ref broker.Offered, revoked);
        Pump(channel, snapshot, () => channel.CurrentRecipeRevision == 0);
        Check(hud.Output == RecipeInput && channel.Pending == null, "Revocation failed to withdraw or reject reactivation.");
    }

    private static void TestDesktopRecipeRoundTrip()
    {
        var snapshot = SteamFriendProtocol.Decode<RepairChannel.Receipt>(Console.ReadLine());
        using var dir = new ScratchRoot();
        var hud = new TestHud();
        var revisions = new List<int>();
        int acknowledged = 0, undo = 0, emptyAfterUndo = 0;
        string Exchange(string path, string payload, string csrf, CancellationToken token)
        {
            token.ThrowIfCancellationRequested();
            Console.WriteLine(SteamFriendProtocol.Encode(new { path, payload, csrf }));
            Console.Out.Flush();
            string raw = Console.ReadLine();
            if (path == RepairChannel.PollPath)
            {
                var input = SteamFriendProtocol.Decode<RepairChannel.PollForm>(payload);
                var reply = SteamFriendProtocol.Decode<RepairChannel.PollReply>(raw);
                if (input.intent == "result" && input.outcome == "applied" &&
                    reply.observedIntent == "result" && reply.observedId == input.commandId)
                    Interlocked.Increment(ref acknowledged);
                if (Volatile.Read(ref undo) == 1 && input.recipeVersion == RepairChannel.RecipeProtocolVersion &&
                    input.activeRecipeRevision == 0 && input.activeRecipeDigest == null &&
                    reply.sequence == input.sequence)
                    Interlocked.Exchange(ref emptyAfterUndo, 1);
            }
            return raw;
        }
        using var channel = new RepairChannel(dir.Path, snapshot.session, new ManualLogSource(), Exchange);
        channel.ConfigureRecipes(hud.Withdraw, hud.Revision);
        foreach (var expected in new[] { FirstRecipeOutput, SecondRecipeOutput })
        {
            int count = revisions.Count;
            Pump(channel, snapshot, () => channel.Pending != null);
            Check(channel.TryApprove(channel.Pending, command =>
            {
                if (!channel.CommitRecipe(command, Utc(), hud.Apply)) return "blocked";
                revisions.Add(command.revision);
                return "applied";
            }), "The desktop recipe offer could not be approved.");
            Pump(channel, snapshot, () => Volatile.Read(ref acknowledged) == count + 1);
            Check(revisions.Count == count + 1 && hud.Output == expected, "The signed grant did not change HUD output.");
        }
        Check(revisions[1] > revisions[0] && channel.UndoRecipe(revisions[1]) &&
            hud.Output == RecipeInput, "Local undo did not restore the original HUD output.");
        Volatile.Write(ref undo, 1);
        Pump(channel, snapshot, () => Volatile.Read(ref emptyAfterUndo) == 1);
        Console.WriteLine(SteamFriendProtocol.Encode(new { done = true, activations = revisions, reverted = true }));
    }
}

using System;
using System.Diagnostics;
using System.IO;
using System.Security.Cryptography;
using System.Text;
using System.Threading;
using BepInEx.Logging;
using PlanetCrafterPlayerSync;

internal static partial class Program
{
    private const string Session = "aabbccddaabbccddaabbccddaabbccdd";
    private const string FirstId = "10203040506070801020304050607080";
    private static readonly string Catalog = new string('a', 64);
    private static readonly string Credential = new string('c', 64);
    private static int count;

    private static void Main(string[] args)
    {
        if (args.Length == 1 && args[0] == "--test-repair-channel-round-trip")
        {
            TestDesktopRoundTrip();
            return;
        }
        if (args.Length == 1 && args[0] == "--desktop-recipe")
        {
            TestDesktopRecipeRoundTrip();
            return;
        }
        if (args.Length == 1 && args[0] == "--desktop-module")
        {
            TestDesktopModuleRoundTrip();
            return;
        }
        TestTypedPolicy();
        TestQuickReviewRouting();
        TestQuickReviewIntent();
        TestReceiptAndApprovedGrant();
        TestOutdatedGrantAfterGenerationChange();
        TestRepeatedSameScopeApprovalPause();
        TestLateGrantAfterSameScopePause();
        TestRecipeActivationLifecycle();
        Console.WriteLine($"Repair channel checks passed: {count}");
    }

    private static void TestQuickReviewRouting()
    {
        var gate = new RepairReviewGate();
        long utc = Utc();
        var request = Request();
        var replacement = Request();
        replacement.id = new string('9', 32);
        Check(gate.ObserveMenu(true, true, request, 1, 1, utc) == RepairReviewGate.MenuTransition.Opened,
            "Without a painted notice, opening ModConfMenu stays on normal navigation.");
        gate.PaintNotice(request, 2, 2);
        Check(gate.ObserveMenu(true, true, request, 2, 2, utc) == RepairReviewGate.MenuTransition.None,
            "A request arriving inside an open menu cannot route.");
        Check(gate.ObserveMenu(false, true, request, 3, 3, utc) == RepairReviewGate.MenuTransition.Closed,
            "Closing consumes the menu edge.");
        gate.PaintNotice(request, 3, 3);
        Check(gate.ObserveMenu(true, true, request, 4, 3.1, utc) == RepairReviewGate.MenuTransition.Route,
            "Current, painted notice routes on the next deliberate menu opening.");
        Check(gate.ObserveMenu(true, true, request, 5, 3.2, utc) == RepairReviewGate.MenuTransition.None,
            "A menu opening can route only once.");
        gate.ObserveMenu(false, true, request, 6, 4, utc);
        gate.PaintNotice(request, 6, 4);
        Check(gate.ObserveMenu(true, true, replacement, 7, 4.1, utc) == RepairReviewGate.MenuTransition.Opened,
            "A replaced command cannot use an earlier notice.");
        gate.ObserveMenu(false, true, request, 8, 5, utc);
        gate.PaintNotice(request, 8, 5);
        Check(gate.ObserveMenu(true, false, request, 9, 5.1, utc) == RepairReviewGate.MenuTransition.Opened &&
            gate.ObserveMenu(true, true, request, 10, 5.2, utc) == RepairReviewGate.MenuTransition.None,
            "Competing UI consumes the opening even if the priority clears.");
        gate.ObserveMenu(false, true, request, 11, 6, utc);
        gate.PaintNotice(request, 11, 6);
        Check(gate.ObserveMenu(true, true, request, 14, 6.1, utc) == RepairReviewGate.MenuTransition.Route &&
            gate.LastOpeningCause == RepairReviewGate.OpeningCause.CurrentNotice && gate.LastNoticeFrames == 3,
            "A repaint gap does not disqualify a still-current visible notice.");
        gate.ObserveMenu(false, true, request, 15, 7, utc);
        gate.PaintNotice(request, 15, 7);
        Check(gate.ObserveMenu(true, true, request, 16, 8.2, utc) == RepairReviewGate.MenuTransition.Route &&
            gate.LastNoticeMilliseconds >= 1100,
            "A slow rendered frame does not disqualify current notice evidence.");
        gate.ObserveMenu(false, true, request, 17, 9, utc);
        gate.PaintNotice(request, 17, 9);
        Check(gate.ObserveMenu(true, true, request, 18, 9.1, request.expiresAt) == RepairReviewGate.MenuTransition.Opened &&
            gate.LastOpeningCause == RepairReviewGate.OpeningCause.Expired,
            "A visually recent yet expired request cannot route.");
        gate.ObserveMenu(false, true, request, 19, 10, utc);
        gate.PaintNotice(request, 19, 10);
        gate.ObserveMenu(false, false, request, 20, 10.1, utc);
        Check(gate.ObserveMenu(true, true, request, 21, 10.2, utc) == RepairReviewGate.MenuTransition.Opened &&
            gate.LastOpeningCause == RepairReviewGate.OpeningCause.Suppressed,
            "A previously suppressed notice cannot route unless it was painted again.");
        gate.ObserveMenu(false, true, request, 22, 11, utc);
        gate.PaintNotice(request, 22, 11);
        gate.ObserveMenu(false, true, null, 23, 11.1, utc);
        Check(gate.ObserveMenu(true, true, request, 24, 11.2, utc) == RepairReviewGate.MenuTransition.Opened &&
            gate.LastOpeningCause == RepairReviewGate.OpeningCause.Unavailable,
            "A notice lost to a liveness gap cannot revive when a request returns.");
    }

    private static void TestQuickReviewIntent()
    {
        var gate = new RepairReviewGate();
        var request = Request();
        long utc = Utc();
        const RepairReviewGate.Action approve = RepairReviewGate.Action.Approve;
        const RepairReviewGate.Action decline = RepairReviewGate.Action.Decline;
        Check(!gate.Allows(request, true, utc) &&
            gate.ObserveReview(request, true, false, 1, utc) == RepairReviewGate.ReviewTransition.None,
            "Clean input alone does not authorize an unpainted review.");
        Check(gate.PaintReview(request, true, 1, utc), "The current review acquires a paint stamp.");
        Check(gate.ObserveReview(request, true, false, 1, utc) == RepairReviewGate.ReviewTransition.None &&
            gate.ObserveReview(request, true, true, 2, utc) == RepairReviewGate.ReviewTransition.None,
            "The paint frame and a subsequent held input cannot arm review.");
        Check(gate.ObserveReview(request, true, false, 3, utc) == RepairReviewGate.ReviewTransition.Ready,
            "A subsequent clean frame arms the same review.");
        Check(gate.PointerUp(request, approve, true, true, utc) == RepairReviewGate.PointerResult.NoCapture,
            "An old mouse release cannot approve.");
        Check(gate.PointerDown(request, approve, true, true, 3, utc) == RepairReviewGate.PointerResult.CleanFrame,
            "The frame that established clean input cannot capture a queued click.");
        Check(gate.PointerDown(request, approve, false, true, 4, utc) == RepairReviewGate.PointerResult.OtherButton &&
            gate.PointerUp(request, approve, true, true, utc) == RepairReviewGate.PointerResult.NoCapture,
            "Another mouse button cannot capture an approval.");
        Check(gate.PointerDown(request, RepairReviewGate.Action.None, true, true, 4, utc) == RepairReviewGate.PointerResult.NoButton,
            "A left click not captured by a native button cannot approve.");
        Check(gate.PointerDown(request, approve, true, true, 4, utc) == RepairReviewGate.PointerResult.Captured &&
            gate.PointerUp(request, decline, true, true, utc) == RepairReviewGate.PointerResult.DifferentAction,
            "A release cannot change the action.");

        gate.PointerDown(request, approve, true, true, 4, utc);
        var replacement = Request();
        gate.ObserveReview(replacement, true, true, 4, utc);
        gate.PaintReview(replacement, true, 4, utc);
        gate.ObserveReview(replacement, true, false, 5, utc);
        Check(gate.PointerUp(replacement, approve, true, true, utc) == RepairReviewGate.PointerResult.NoCapture,
            "Replacement cannot use the previous request's pointer capture, even for the same command fields.");
        Check(gate.PointerDown(replacement, approve, true, true, 6, utc) == RepairReviewGate.PointerResult.Captured &&
            gate.PointerUp(replacement, approve, true, true, utc) == RepairReviewGate.PointerResult.Matched &&
            gate.PointerUp(replacement, approve, true, true, utc) == RepairReviewGate.PointerResult.NotReady,
            "One fresh deliberate native click is consumed once, even when both events share a frame.");

        gate.PaintReview(request, true, 6, utc);
        gate.ObserveReview(request, true, false, 7, utc);
        gate.NativeDown(request, "Return", true, true, utc);
        Check(!gate.NativeSubmit(request, decline, "Return", false, false, true, utc),
            "A repeated key-down cannot submit.");
        Check(gate.NativeSubmit(request, decline, "Return", false, true, true, utc),
            "A native keyboard release can complete a deliberate decline.");
        gate.PaintReview(request, true, 8, utc);
        gate.ObserveReview(request, true, false, 9, utc);
        gate.NativeDown(request, "JoystickButton0", true, true, utc);
        Check(gate.NativeSubmit(request, approve, "JoystickButton0", true, false, true, utc),
            "A deliberate native controller submit remains available.");

        gate.PaintReview(request, true, 10, utc);
        gate.ObserveReview(request, true, false, 11, utc);
        gate.PointerDown(request, approve, true, true, 12, utc);
        Check(gate.ObserveReview(null, false, true, 12, utc) == RepairReviewGate.ReviewTransition.Cleared,
            "Loading or priority loss retires the review.");
        Check(gate.PointerUp(request, approve, true, false, utc) == RepairReviewGate.PointerResult.NotReady,
            "A release cannot cross an eligibility gap.");
        gate.PaintReview(request, true, 13, utc);
        gate.ObserveReview(request, true, false, 14, utc);
        gate.NativeDown(request, "Return", true, true, utc);
        Check(gate.ClearReview(), "Closing retires native capture.");
        gate.PaintReview(request, true, 15, utc);
        gate.ObserveReview(request, true, false, 16, utc);
        Check(!gate.NativeSubmit(request, approve, "Return", false, true, true, utc),
            "Reopening cannot consume the previous view's key release.");
        Check(!gate.Allows(request, true, request.expiresAt), "Expiry disables the review immediately.");
    }

    private static long Utc() => DateTimeOffset.UtcNow.ToUnixTimeSeconds();

    private static void Check(bool result, string message)
    {
        if (!result) throw new InvalidOperationException(message);
        count++;
    }

    private static RepairChannel.Build Build(string guid, string version = "1.0.0") => new RepairChannel.Build
    {
        guid = guid, version = version, sha256 = new string('b', 64),
    };

    private static RepairChannel.Receipt Snapshot(string role = "solo", long generation = 1) => new RepairChannel.Receipt
    {
        role = role, generation = generation, verified = true, catalogSha256 = Catalog,
        gameModule = "40300496-8ff8-4d16-bb4a-13de1143f7b8",
        kit = new[] { Build("davemuziek.planetcrafter.architect", "1.6.2") },
        decisions = new[] { new RepairChannel.Decision { id = "architect-ghost", revision = 1, state = "armed" } },
        incidents = Array.Empty<RepairChannel.Incident>(),
    };

    private static RepairChannel.Command Request(string origin = "local") => new RepairChannel.Command
    {
        id = FirstId, operation = "withdraw", repairId = "architect-ghost", revision = 1,
        origin = origin, expiresAt = Utc() + 40,
    };

    private static void TestTypedPolicy()
    {
        var builds = new[] { Build("test.Z", "1.0+1"), Build("test.a") };
        string canonical = "test.a\t1.0.0\t" + builds[1].sha256 + "\ntest.z\t1.0+1\t" + builds[0].sha256 + "\n";
        string hash = Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(canonical))).ToLowerInvariant();
        Check(RepairChannel.KitSha256(builds) == hash, "Kit digest does not match the documented UTF-8 rows.");
        Array.Reverse(builds);
        builds[1].sha256 = builds[1].sha256.ToUpperInvariant();
        Check(RepairChannel.KitSha256(builds) == hash, "Canonical sorting or normalization is inconsistent.");
        Check(RepairChannel.KitSha256(new[] { Build("foo"), Build("FOO") }) == null, "Duplicate build GUID passed.");
        Check(RepairChannel.KitSha256(new[] { Build("mod/path") }) == null, "Path in a build field passed.");

        long now = Utc();
        var cmd = Request();
        var local = Snapshot();
        Check(RepairChannel.AllowedCommand(cmd, local, now), "Reviewed local operation refused.");
        var remote = Request("remote");
        Check(!RepairChannel.AllowedCommand(remote, local, now), "A remote operation entered a solo game.");
        Check(RepairChannel.AllowedCommand(remote, Snapshot("host"), now), "Reviewed operation refused in the host.");
        cmd.expiresAt = now;
        Check(!RepairChannel.AllowedCommand(cmd, local, now), "Expired operation accepted.");
        cmd = Request();
        cmd.revision++;
        Check(!RepairChannel.AllowedCommand(cmd, local, now), "Different rule revision accepted.");
        cmd = Request();
        cmd.operation = "write";
        Check(!RepairChannel.AllowedCommand(cmd, local, now), "Unknown operation accepted.");
        cmd.operation = "activate";
        local.decisions[0].state = "withdrawn";
        local.decisions[0].reason = "preference-off";
        Check(!RepairChannel.AllowedCommand(cmd, local, now), "Restore overrode the operator preference.");
        local.decisions[0].reason = "operator-disabled";
        Check(RepairChannel.AllowedCommand(cmd, local, now), "Reviewed paused rule could not be restored.");
        local.verified = false;
        Check(!RepairChannel.AllowedCommand(cmd, local, now), "Unverified kit accepted.");
        var grant = new RepairChannel.PollReply { command = cmd, grantId = cmd.id, grantUntil = now + 4 };
        Check(RepairChannel.ValidGrant(grant, cmd, now), "Matched short grant refused.");
        grant.grantUntil++;
        Check(!RepairChannel.ValidGrant(grant, cmd, now), "Overlong grant accepted.");
        grant.grantUntil = now + 2;
        grant.grantId = new string('3', 32);
        Check(!RepairChannel.ValidGrant(grant, cmd, now), "Grant for different command accepted.");
    }

    private static void TestReceiptAndApprovedGrant()
    {
        using var dir = new ScratchRoot();
        var transport = new FixtureTransport { WrongNonce = true, Offered = Request() };
        using var channel = new RepairChannel(dir.Path, Session, new ManualLogSource(), transport.Exchange);
        var snapshot = Snapshot();
        Pump(channel, snapshot, () => Volatile.Read(ref transport.Polls) > 0 && File.Exists(dir.Receipt));
        channel.Tick(snapshot);
        Check(channel.Pending == null, "Mismatched reply nonce exposed a command.");
        transport.WrongNonce = false;
        Pump(channel, snapshot, () => channel.Pending != null);
        var pending = channel.Pending;
        Check(pending.operation == "withdraw" && pending.repairId == "architect-ghost", "Different command was rendered.");
        Check(Volatile.Read(ref transport.Grants) == 0, "Desktop granted a command before the approving click.");
        int applied = 0, gameThread = Environment.CurrentManagedThreadId;
        Check(channel.TryApprove(pending, c =>
        {
            if (Environment.CurrentManagedThreadId != gameThread || c.id != FirstId)
                return "blocked";
            applied++;
            return "applied";
        }), "F7 approval refused the current request.");
        Check(applied == 0 && channel.Pending == null, "F7 approval ran a patch synchronously.");
        Check(!channel.TryApprove(pending, c => "applied"), "Same request was approved twice.");
        Pump(channel, snapshot, () => Volatile.Read(ref transport.Results) > 0);
        Check(applied == 1 && transport.Outcome == "applied", "One authenticated grant did not apply exactly once.");
        var receipt = SteamFriendProtocol.Decode<RepairChannel.Receipt>(File.ReadAllText(dir.Receipt));
        Check(receipt.schema == 1 && receipt.session == Session && receipt.sequence > 0 && receipt.generation == 1,
            "Published repair receipt lacked the authorized local game scope.");
        Check(receipt.kit.Length == 1 && receipt.decisions.Length == 1 && receipt.verified,
            "Published review evidence is incomplete.");
        Check(File.ReadAllText(dir.DummyMod) == "original binary placeholder", "Receipt touched a vendor file.");
    }

    private static void TestOutdatedGrantAfterGenerationChange()
    {
        using var dir = new ScratchRoot();
        using var release = new ManualResetEventSlim(false);
        var transport = new FixtureTransport { Offered = Request("remote"), ReleaseGrant = release };
        using var channel = new RepairChannel(dir.Path, Session, new ManualLogSource(), transport.Exchange);
        var original = Snapshot("host");
        Pump(channel, original, () => channel.Pending != null && File.Exists(dir.Receipt));
        int applied = 0;
        Check(channel.TryApprove(channel.Pending, _ => { applied++; return "applied"; }), "Host approval refused.");
        Pump(channel, original, () => Volatile.Read(ref transport.Grants) != 0);
        var changed = Snapshot("solo", 2);
        channel.Tick(changed);
        release.Set();
        Pump(channel, changed, () => Volatile.Read(ref transport.Polls) >= 3);
        channel.Tick(changed);
        Check(applied == 0 && channel.Pending == null, "Late grant crossed a world or receipt generation change.");
        Check(Volatile.Read(ref transport.Results) == 0, "Discarded grant reported success.");
    }

    private static void TestRepeatedSameScopeApprovalPause()
    {
        using var dir = new ScratchRoot();
        var transport = new FixtureTransport { Offered = Request() };
        using var channel = new RepairChannel(dir.Path, Session, new ManualLogSource(), transport.Exchange);
        var unchanged = Snapshot("host");
        Pump(channel, unchanged, () => channel.Pending != null && File.Exists(dir.Receipt));
        string nonce = transport.LastBridgeNonce;
        for (int i = 0; i < 3; i++)
        {
            var previous = channel.Pending;
            long sequence = Interlocked.Read(ref transport.LastSequence);
            channel.Tick(unchanged, false);
            Check(channel.Pending == null && !channel.TryApprove(previous, _ => "applied"),
                "Sector load left the previously visible request authorizable.");
            Pump(channel, unchanged, () => Interlocked.Read(ref transport.LastSequence) > sequence, authorize: false);
            Check(transport.LastBridgeNonce == nonce && channel.Pending == null && Volatile.Read(ref transport.Grants) == 0,
                "Suspension changed the nonce or requested a grant.");
            channel.Tick(unchanged);
            Pump(channel, unchanged, () => channel.Pending != null);
            Check(channel.Pending.id == previous.id && !ReferenceEquals(channel.Pending, previous) &&
                !channel.TryApprove(previous, _ => "applied"), "The earlier F7 action revived after recovery.");
        }
        int applied = 0;
        Check(channel.TryApprove(channel.Pending, _ => { applied++; return "applied"; }), "Fresh F7 approval was refused.");
        Pump(channel, unchanged, () => Volatile.Read(ref transport.Results) > 0);
        Check(applied == 1 && transport.LastBridgeNonce == nonce && transport.Outcome == "applied",
            "Fresh approval did not complete on the original broker scope.");
    }

    private static void TestLateGrantAfterSameScopePause()
    {
        using var dir = new ScratchRoot();
        using var release = new ManualResetEventSlim(false);
        var original = Request("remote");
        var transport = new FixtureTransport { Offered = original, ReleaseGrant = release };
        using var channel = new RepairChannel(dir.Path, Session, new ManualLogSource(), transport.Exchange);
        var unchanged = Snapshot("host");
        Pump(channel, unchanged, () => channel.Pending != null && File.Exists(dir.Receipt));
        string nonce = transport.LastBridgeNonce;
        int applied = 0;
        Check(channel.TryApprove(channel.Pending, _ => { applied++; return "applied"; }), "Original host approval refused.");
        Pump(channel, unchanged, () => Volatile.Read(ref transport.Grants) == 1);
        long sequence = Interlocked.Read(ref transport.LastSequence);
        channel.Tick(unchanged, false);
        channel.Tick(unchanged, true);
        release.Set();
        Pump(channel, unchanged, () => Volatile.Read(ref transport.Results) == 1);
        Check(applied == 0 && transport.Outcome == "blocked" && transport.LastBridgeNonce == nonce &&
            Interlocked.Read(ref transport.LastSequence) > sequence, "A grant that crossed loading changed gameplay or reset the broker.");

        transport.Offered = original;
        int polls = Volatile.Read(ref transport.Polls);
        Pump(channel, unchanged, () => Volatile.Read(ref transport.Polls) >= polls + 2);
        channel.Tick(unchanged);
        Check(channel.Pending == null, "An ID with a previously submitted grant was offered again.");

        var replacement = Request("remote");
        replacement.id = new string('a', 32);
        transport.Offered = replacement;
        Pump(channel, unchanged, () => channel.Pending?.id == replacement.id);
        Check(channel.TryApprove(channel.Pending, _ => { applied++; return "applied"; }), "Fresh command could not be approved.");
        Pump(channel, unchanged, () => Volatile.Read(ref transport.Results) == 2);
        Check(applied == 1 && transport.Outcome == "applied" && transport.LastBridgeNonce == nonce,
            "A freshly approved replacement did not complete in the same world.");
    }

    private static void Pump(RepairChannel channel, RepairChannel.Receipt snapshot, Func<bool> ready, bool authorize = true)
    {
        var timer = Stopwatch.StartNew();
        while (timer.Elapsed < TimeSpan.FromSeconds(7))
        {
            channel.Tick(snapshot, authorize);
            if (ready()) return;
            Thread.Sleep(10);
        }
        throw new InvalidOperationException("Timed out waiting for an isolated repair channel step.");
    }
}

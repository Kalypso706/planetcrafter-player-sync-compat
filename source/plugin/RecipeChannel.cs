using System;
using System.Globalization;
using System.Security.Cryptography;
using System.Text;

namespace PlanetCrafterPlayerSync
{
    internal sealed partial class RepairChannel
    {
        internal const int RecipeProtocolVersion = 1;
        internal const string HudRecipeId = "hud-power";

        private int recipeVersion, recipeRevokeThrough, latestRecipeRevision;
        private long recipesApplied, recipesWithdrawn, recipeRevocations;
        private LiveRecipe activeRecipe;
        private string activeRecipeDigest, latestRecipeDigest;
        private Action withdrawRecipe;
        private Func<long, int> readRecipeRevision;

        internal void ConfigureRecipes(Action withdraw, Func<long, int> readRevision)
        {
            withdrawRecipe = withdraw ?? throw new ArgumentNullException(nameof(withdraw));
            readRecipeRevision = readRevision ?? throw new ArgumentNullException(nameof(readRevision));
        }

        internal int CurrentRecipeRevision => activeRecipe?.revision ?? 0;

        internal static bool IsRecipe(Command command) => command?.repairId == HudRecipeId;

        internal static bool SameRecipe(LiveRecipe a, LiveRecipe b) =>
            ReferenceEquals(a, b) || a != null && b != null && a.schema == b.schema &&
            a.id == b.id && a.revision == b.revision && a.expires == b.expires && a.revoked == b.revoked &&
            a.target == b.target && a.version == b.version && a.sha256 == b.sha256 &&
            a.hook == b.hook && a.pattern == b.pattern && a.guard == b.guard && a.output == b.output;

        // The desktop verifies the signed release before offering it. Bind
        // this exact parsed recipe to the operator's approval and later grant.
        // The field order is the same as the signed catalogue's canonical
        // payload. The recipe grammar admits only unescaped ASCII strings.
        internal static string RecipeDigest(LiveRecipe r)
        {
            string canonical = SteamFriendProtocol.Encode(new
            {
                r.schema, r.id, r.revision, r.expires, r.revoked, r.target, r.version,
                r.sha256, r.hook, r.pattern, r.guard, r.output
            });
            using var sha = SHA256.Create();
            var digest = new StringBuilder(64);
            foreach (byte b in sha.ComputeHash(Encoding.UTF8.GetBytes(canonical)))
                digest.Append(b.ToString("x2", CultureInfo.InvariantCulture));
            return digest.ToString();
        }

        private bool CanRunCommand(Command command, Receipt receipt, long utc)
        {
            if (IsModule(command))
                return CanRunModuleCommand(command, receipt, utc);
            if (!IsRecipe(command))
                return command?.recipe == null && string.IsNullOrEmpty(command?.recipeDigest) &&
                    AllowedCommand(command, receipt, utc);
            if (recipeVersion != RecipeProtocolVersion || !ReadyReceipt(receipt) ||
                command.origin != "local" || !Hex(command.id, 32) || !Hex(command.recipeDigest, 64) ||
                command.expiresAt <= utc || command.expiresAt - utc > CommandSeconds ||
                command.revision <= recipeRevokeThrough)
                return false;
            if (command.operation == "withdraw")
                return command.recipe == null && CurrentRecipeRevision == command.revision &&
                    activeRecipeDigest == command.recipeDigest;
            var recipe = command.recipe;
            if (command.operation != "activate" || recipe == null || !command.recipeVerified ||
                recipe.revision != command.revision || recipe.revoked || recipe.expires <= utc ||
                recipe.revision < latestRecipeRevision || recipe.revision <= CurrentRecipeRevision ||
                (recipe.revision == latestRecipeRevision && command.recipeDigest != latestRecipeDigest) ||
                receipt.kit == null)
                return false;
            return Array.Exists(receipt.kit, build => build != null &&
                string.Equals(build.guid, recipe.target, StringComparison.OrdinalIgnoreCase) &&
                build.version == recipe.version && build.sha256 == recipe.sha256);
        }

        internal bool CommitRecipe(Command command, long utc, Func<LiveRecipe, bool> apply)
        {
            if (!IsRecipe(command) || !authorizationReady || !Fresh(System.Diagnostics.Stopwatch.GetTimestamp()) ||
                !CanRunCommand(command, current, utc))
                return false;
            if (command.operation == "withdraw")
                return WithdrawCurrentRecipe("approved withdrawal");
            if (apply == null || !apply(command.recipe))
                return false;
            activeRecipe = command.recipe;
            activeRecipeDigest = command.recipeDigest;
            latestRecipeRevision = command.revision;
            latestRecipeDigest = command.recipeDigest;
            recipesApplied++;
            log.LogInfo("HUD recipe applied. " + RecipeCounts());
            return true;
        }

        internal bool UndoRecipe(int revision)
        {
            if (revision <= 0 || revision != CurrentRecipeRevision)
                return false;
            if (IsRecipe(pending))
            {
                abandonedApproval = pending;
                pending = null;
                scopeDrops++;
            }
            if (choice?.Intent == "approve" && IsRecipe(choice.Command))
            {
                abandonedApproval = choice.Command;
                choice = null;
                scopeDrops++;
            }
            if (choice == null)
                intentDeadline = 0;
            return WithdrawCurrentRecipe("local undo");
        }

        private bool WithdrawCurrentRecipe(string reason)
        {
            if (activeRecipe == null)
                return false;
            activeRecipe = null;
            activeRecipeDigest = null;
            withdrawRecipe?.Invoke();
            recipesWithdrawn++;
            nextPoll = 0;
            log.LogInfo("HUD recipe restored to baseline. reason=" + reason + " " + RecipeCounts());
            return true;
        }

        private void MaintainRecipe(long now, long utc)
        {
            if (activeRecipe == null) return;
            if (activeRecipe.expires <= utc)
                WithdrawCurrentRecipe("recipe expired");
            else if (!authorizationReady || !Fresh(now) || recipeVersion != RecipeProtocolVersion)
                WithdrawCurrentRecipe("verification lost");
            else if (readRecipeRevision(utc) != activeRecipe.revision)
                WithdrawCurrentRecipe("HUD target inactive");
        }

        private void ObserveRecipeProtocol(PollResult result)
        {
            recipeVersion = result.RecipeVersion;
            if (recipeVersion != RecipeProtocolVersion)
            {
                WithdrawCurrentRecipe("desktop capability unavailable");
                return;
            }
            if (result.Reply.revokeRecipeThrough <= recipeRevokeThrough)
                return;
            recipeRevokeThrough = result.Reply.revokeRecipeThrough;
            recipeRevocations++;
            if (CurrentRecipeRevision != 0 && CurrentRecipeRevision <= recipeRevokeThrough)
                WithdrawCurrentRecipe("signed revocation");
            log.LogInfo("HUD recipe revocation observed. " + RecipeCounts());
        }

        private string RecipeCounts() =>
            $"recipeApplications={recipesApplied} recipeWithdrawals={recipesWithdrawn} recipeRevocations={recipeRevocations}";
    }
}

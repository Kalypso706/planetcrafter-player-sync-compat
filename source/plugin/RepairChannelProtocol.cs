using System;
using System.Globalization;
using System.Security.Cryptography;
using System.Text;
using Newtonsoft.Json;

namespace PlanetCrafterPlayerSync
{
    // Presentation-only guard. The bridge still performs its normal session,
    // command and file-proof checks after a deliberate review action.
    internal sealed class RepairReviewGate
    {
        internal enum MenuTransition { None, Opened, Closed, Route }
        internal enum OpeningCause { Unpainted, CurrentNotice, Suppressed, Unavailable, Replaced, Expired }
        internal enum ReviewTransition { None, Ready, Cleared }
        internal enum Action { None, Approve, Decline }
        internal enum PointerResult { Captured, Matched, OtherButton, NoButton, NotReady, CleanFrame, NoCapture, DifferentAction }

        private RepairChannel.Command notice, painted, pressed, nativePressed;
        private string nativeKey;
        private bool menuOpen, armed;
        private int noticeFrame, paintFrame, readyFrame;
        private double noticeTime;
        private bool noticeWasPainted;
        private OpeningCause lostNotice;
        private Action pressedAction;

        internal OpeningCause LastOpeningCause { get; private set; }
        internal int LastNoticeFrames { get; private set; }
        internal long LastNoticeMilliseconds { get; private set; }

        private static bool Fresh(RepairChannel.Command request, long utc) => request != null && request.expiresAt > utc;

        internal void PaintNotice(RepairChannel.Command request, int frame, double realtime)
        {
            notice = request;
            noticeFrame = frame;
            noticeTime = realtime;
            noticeWasPainted = true;
            lostNotice = OpeningCause.Unpainted;
        }

        internal MenuTransition ObserveMenu(bool open, bool eligible, RepairChannel.Command request,
            int frame, double realtime, long utc)
        {
            var cause = NoticeCause(eligible, request, utc);
            bool currentNotice = cause == OpeningCause.CurrentNotice;
            if (open == menuOpen)
            {
                if (!open && !currentNotice && notice != null)
                {
                    lostNotice = cause;
                    notice = null;
                }
                return MenuTransition.None;
            }
            menuOpen = open;
            if (open)
            {
                LastOpeningCause = cause;
                LastNoticeFrames = noticeWasPainted && frame >= noticeFrame ? frame - noticeFrame : -1;
                LastNoticeMilliseconds = noticeWasPainted && realtime >= noticeTime ?
                    (long)Math.Min(60000, 1000 * (realtime - noticeTime)) : -1;
            }
            notice = null;
            noticeWasPainted = false;
            lostNotice = OpeningCause.Unpainted;
            return !open ? MenuTransition.Closed : currentNotice ? MenuTransition.Route : MenuTransition.Opened;
        }

        private OpeningCause NoticeCause(bool eligible, RepairChannel.Command request, long utc)
        {
            if (!eligible) return OpeningCause.Suppressed;
            if (request != null && !Fresh(request, utc) || notice != null && !Fresh(notice, utc))
                return OpeningCause.Expired;
            if (request == null) return OpeningCause.Unavailable;
            if (notice == null) return lostNotice;
            return ReferenceEquals(notice, request) ? OpeningCause.CurrentNotice : OpeningCause.Replaced;
        }

        internal bool PaintReview(RepairChannel.Command request, bool eligible, int frame, long utc)
        {
            if (!eligible || !Fresh(request, utc) || ReferenceEquals(painted, request)) return false;
            ClearReview();
            painted = request;
            paintFrame = frame;
            return true;
        }

        internal ReviewTransition ObserveReview(RepairChannel.Command request, bool eligible, bool inputHeld,
            int frame, long utc)
        {
            if (!eligible || !Fresh(request, utc) || !ReferenceEquals(painted, request))
                return ClearReview() ? ReviewTransition.Cleared : ReviewTransition.None;
            if (!armed && frame > paintFrame && !inputHeld)
            {
                armed = true;
                readyFrame = frame;
                return ReviewTransition.Ready;
            }
            return ReviewTransition.None;
        }

        internal bool Allows(RepairChannel.Command request, bool eligible, long utc) =>
            eligible && armed && Fresh(request, utc) && ReferenceEquals(painted, request);

        internal PointerResult PointerDown(RepairChannel.Command request, Action action, bool leftPress,
            bool eligible, int frame, long utc)
        {
            pressed = null;
            pressedAction = Action.None;
            if (!leftPress) return PointerResult.OtherButton;
            if (!Allows(request, eligible, utc)) return PointerResult.NotReady;
            if (frame <= readyFrame) return PointerResult.CleanFrame;
            if (action == Action.None) return PointerResult.NoButton;
            pressed = request;
            pressedAction = action;
            return PointerResult.Captured;
        }

        internal PointerResult PointerUp(RepairChannel.Command request, Action action, bool leftRelease, bool eligible, long utc)
        {
            var result = !leftRelease ? PointerResult.OtherButton :
                !Allows(request, eligible, utc) ? PointerResult.NotReady :
                pressed == null ? PointerResult.NoCapture :
                action == Action.None ? PointerResult.NoButton :
                action != pressedAction || !ReferenceEquals(pressed, request) ? PointerResult.DifferentAction :
                PointerResult.Matched;
            pressed = null;
            pressedAction = Action.None;
            if (result == PointerResult.Matched) ClearReview();
            return result;
        }

        internal void NativeDown(RepairChannel.Command request, string key, bool freshSubmit, bool eligible, long utc)
        {
            if (!freshSubmit || string.IsNullOrEmpty(key) || !Allows(request, eligible, utc)) return;
            nativePressed = request;
            nativeKey = key;
        }

        internal bool NativeSubmit(RepairChannel.Command request, Action action, string key,
            bool freshDown, bool release, bool eligible, long utc)
        {
            bool samePress = ReferenceEquals(nativePressed, request) && nativeKey == key;
            if (release && samePress)
            {
                nativePressed = null;
                nativeKey = null;
            }
            if (!samePress || (!freshDown && !release) || action == Action.None || !Allows(request, eligible, utc))
                return false;
            ClearReview();
            return true;
        }

        internal bool ClearReview()
        {
            bool changed = painted != null || pressed != null || nativePressed != null || armed;
            painted = pressed = nativePressed = null;
            nativeKey = null;
            pressedAction = Action.None;
            armed = false;
            return changed;
        }

        internal void Reset()
        {
            notice = null;
            noticeWasPainted = false;
            lostNotice = OpeningCause.Unpainted;
            menuOpen = false;
            ClearReview();
        }
    }

    internal sealed partial class RepairChannel
    {
        internal const int Schema = 1;
        internal const string SessionPath = "/api/game-repairs/session";
        internal const string PollPath = "/api/game-repairs/poll";
        private const int MaxBuilds = 256;
        private const int MaxDecisions = 64;
        private const int MaxIncidents = 64;
        private const int CommandSeconds = 45;
        private const int GrantSeconds = 4;

        internal sealed class Build
        {
            public string guid, version, sha256;
        }

        internal sealed class Decision
        {
            public string id, state, reason;
            public int revision;
            public long checks, interventions, errors;
        }

        internal sealed class Incident
        {
            public string fingerprint;
            public long count;
        }

        // The runtime owns the source snapshot. The channel stamps and copies
        // it before a worker can observe it.
        internal sealed class Receipt
        {
            public int schema;
            public string session, catalogSha256, role, gameModule;
            public long sequence, generation, at, dropped;
            public bool verified;
            public Build[] kit;
            public Decision[] decisions;
            public Incident[] incidents;
        }

        internal sealed class Command
        {
            public string id, operation, repairId, origin;
            public int revision;
            public long expiresAt;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public LiveRecipe recipe;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public string recipeDigest;
            internal bool recipeVerified;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public ModuleFields module;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public string moduleDigest, moduleEnvelope;
            internal LiveModulePrepared preparedModule;

            internal bool Same(Command other) =>
                other != null && id == other.id && operation == other.operation && repairId == other.repairId &&
                origin == other.origin && revision == other.revision && expiresAt == other.expiresAt &&
                recipeDigest == other.recipeDigest && SameRecipe(recipe, other.recipe) &&
                moduleDigest == other.moduleDigest && moduleEnvelope == other.moduleEnvelope && SameModule(module, other.module);
        }

        internal sealed class SessionReply
        {
            public int schema;
            public string session, csrf;
            public int recipeVersion;
            public int moduleVersion;
        }

        internal class PollScope
        {
            public int schema;
            public string session, bridgeNonce, nonce, catalogSha256, kitSha256, role;
            public long generation, sequence;

            internal bool Same(PollScope other) =>
                other != null && schema == Schema && other.schema == schema &&
                session == other.session && bridgeNonce == other.bridgeNonce && nonce == other.nonce &&
                catalogSha256 == other.catalogSha256 && kitSha256 == other.kitSha256 &&
                role == other.role && generation == other.generation && sequence == other.sequence;
        }

        internal sealed class PollForm : PollScope
        {
            public string commandId, intent, outcome;
            [JsonProperty(DefaultValueHandling = DefaultValueHandling.Ignore)] public int recipeVersion;
            [JsonProperty(DefaultValueHandling = DefaultValueHandling.Ignore)] public int activeRecipeRevision;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public string activeRecipeDigest;
            [JsonProperty(DefaultValueHandling = DefaultValueHandling.Ignore)] public int moduleVersion;
            [JsonProperty(NullValueHandling = NullValueHandling.Ignore)] public ModuleRevision[] activeModules;
        }

        internal sealed class PollReply : PollScope
        {
            public Command command;
            public string grantId, observedId, observedIntent;
            public long grantUntil;
            public int revokeRecipeThrough;
            public ModuleRevision[] revokeModules;
        }

        private sealed class ActiveScope
        {
            internal readonly string Session, BridgeNonce, CatalogSha256, KitSha256, Role;
            internal readonly long Generation;

            internal ActiveScope(string session, Receipt receipt, string kitSha256)
            {
                Session = session;
                BridgeNonce = Guid.NewGuid().ToString("N");
                CatalogSha256 = receipt.catalogSha256;
                KitSha256 = kitSha256;
                Role = receipt.role;
                Generation = receipt.generation;
            }

            internal bool Same(Receipt receipt, string kitSha256) =>
                Generation == receipt.generation && CatalogSha256 == receipt.catalogSha256 &&
                Role == receipt.role && KitSha256 == kitSha256;

            internal PollForm Form(long sequence, ActionChoice choice) => new PollForm
            {
                schema = Schema, session = Session, role = Role, bridgeNonce = BridgeNonce,
                nonce = Guid.NewGuid().ToString("N"), generation = Generation, sequence = sequence,
                catalogSha256 = CatalogSha256, kitSha256 = KitSha256,
                commandId = choice?.Command.id, intent = choice?.Intent, outcome = choice?.Outcome,
            };
        }

        private sealed class ActionChoice
        {
            internal readonly Command Command;
            internal readonly string Intent, Outcome;
            internal readonly Func<Command, string> Apply;

            internal ActionChoice(Command command, string intent, string outcome = null, Func<Command, string> apply = null)
            {
                Command = command;
                Intent = intent;
                Outcome = outcome;
                Apply = apply;
            }
        }

        internal static bool Hex(string value, int length)
        {
            if (value == null || value.Length != length)
                return false;
            foreach (char c in value)
                if ((c < '0' || c > '9') && (c < 'a' || c > 'f'))
                    return false;
            return true;
        }

        private static bool Token(string value, int limit, bool plus = false)
        {
            if (string.IsNullOrEmpty(value) || value.Length > limit)
                return false;
            foreach (char c in value)
                if ((c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
                    c != '_' && c != '-' && c != '.' && !(plus && c == '+'))
                    return false;
            return true;
        }

        internal static string KitSha256(Build[] builds)
        {
            if (builds == null || builds.Length > MaxBuilds)
                return null;
            var rows = new string[builds.Length];
            for (int i = 0; i < builds.Length; i++)
            {
                var b = builds[i];
                string hash = b?.sha256?.ToLowerInvariant();
                if (b == null || !Token(b.guid, 128) || !Token(b.version, 64, true) || !Hex(hash, 64))
                    return null;
                rows[i] = b.guid.ToLowerInvariant() + "\t" + b.version + "\t" + hash + "\n";
            }
            Array.Sort(rows, StringComparer.Ordinal);
            var data = new StringBuilder();
            string previous = null;
            foreach (var row in rows)
            {
                string guid = row.Substring(0, row.IndexOf('\t'));
                if (guid == previous)
                    return null;
                previous = guid;
                data.Append(row);
            }
            using (var sha = SHA256.Create())
            {
                var digest = new StringBuilder(64);
                foreach (byte b in sha.ComputeHash(Encoding.UTF8.GetBytes(data.ToString())))
                    digest.Append(b.ToString("x2", CultureInfo.InvariantCulture));
                return digest.ToString();
            }
        }

        internal static bool ReadyReceipt(Receipt receipt) =>
            receipt != null && receipt.verified && receipt.generation > 0 && Hex(receipt.catalogSha256, 64) &&
            (receipt.role == "host" || receipt.role == "guest" || receipt.role == "solo");

        internal static bool AllowedCommand(Command command, Receipt current, long now)
        {
            if (!ReadyReceipt(current) || command == null || !Hex(command.id, 32) || !Token(command.repairId, 64) ||
                command.revision < 1 || command.expiresAt <= now || command.expiresAt - now > CommandSeconds ||
                (command.origin != "local" && (command.origin != "remote" || current.role != "host")) ||
                current.decisions == null || current.decisions.Length > MaxDecisions)
                return false;
            foreach (var row in current.decisions)
            {
                if (row == null || row.id != command.repairId || row.revision != command.revision)
                    continue;
                switch (command.operation)
                {
                    case "activate": return row.state == "withdrawn" && row.reason == "operator-disabled";
                    case "withdraw": return row.state == "armed" || row.state == "intervened";
                    default: return false;
                }
            }
            return false;
        }

        internal static bool ValidGrant(PollReply reply, Command command, long now) =>
            reply.grantId == command.id && reply.command != null && command.Same(reply.command) &&
            (!IsModule(command) || command.operation != "activate" || reply.command.preparedModule != null) &&
            reply.grantUntil > now && reply.grantUntil - now <= GrantSeconds &&
            reply.grantUntil <= command.expiresAt;

        private static Receipt Freeze(Receipt receipt, string session, long sequence, long utc)
        {
            if (receipt?.kit == null || receipt.kit.Length > MaxBuilds ||
                receipt.decisions == null || receipt.decisions.Length > MaxDecisions ||
                receipt.incidents == null || receipt.incidents.Length > MaxIncidents ||
                Array.Exists(receipt.kit, row => row == null) || Array.Exists(receipt.decisions, row => row == null) ||
                Array.Exists(receipt.incidents, row => row == null))
                return null;
            return new Receipt
            {
                schema = Schema, session = session, sequence = sequence, generation = receipt.generation, at = utc,
                catalogSha256 = receipt.catalogSha256, role = receipt.role, verified = receipt.verified,
                gameModule = receipt.gameModule, dropped = receipt.dropped,
                kit = Array.ConvertAll(receipt.kit, x => new Build { guid = x.guid, version = x.version, sha256 = x.sha256 }),
                decisions = Array.ConvertAll(receipt.decisions, x => new Decision
                {
                    id = x.id, revision = x.revision, state = x.state, reason = x.reason,
                    checks = x.checks, interventions = x.interventions, errors = x.errors,
                }),
                incidents = Array.ConvertAll(receipt.incidents, x => new Incident
                {
                    fingerprint = x.fingerprint, count = x.count,
                }),
            };
        }
    }
}

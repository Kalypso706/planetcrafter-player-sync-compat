using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Threading;
using System.Threading.Tasks;

namespace PlanetCrafterPlayerSync
{
    internal sealed partial class RepairChannel
    {
        internal const int ModuleProtocolVersion = 1;
        private const int ModulePollBytes = 32 * 1024;
        private const int MaxModules = 16;
        private const int MaxModuleFloors = 32;
        private const int MaxModuleEnvelope = 4 * ((8192 + 2) / 3);

        internal sealed class ModuleFields
        {
            public int schema, revision;
            public long expires;
            public bool revoked;
            public string id, target, version, sha256, moduleSha256, entry, summary;

            internal bool Matches(LiveModulePrepared prepared)
            {
                var m = prepared.Manifest;
                return schema == m.schema && revision == m.revision && expires == m.expires && revoked == m.revoked &&
                    id == m.id && target == m.target && version == m.version && sha256 == m.sha256 &&
                    moduleSha256 == m.moduleSha256 && entry == m.entry && summary == m.summary;
            }

            internal bool Same(ModuleFields other) =>
                other != null && schema == other.schema && revision == other.revision && expires == other.expires &&
                revoked == other.revoked && id == other.id && target == other.target && version == other.version &&
                sha256 == other.sha256 && moduleSha256 == other.moduleSha256 && entry == other.entry &&
                summary == other.summary;
        }

        internal sealed class ModuleRevision
        {
            public string id, digest;
            public int revision;
            public string target;
            internal bool Quarantined;
        }

        private sealed class ModuleFloor
        {
            internal int Applied, Revoked;
            internal string Digest;
        }

        private sealed class ActiveModule
        {
            internal readonly ModuleFields Fields;
            internal readonly string Digest;
            internal bool Quarantined;

            internal ActiveModule(ModuleFields fields, string digest)
            {
                Fields = fields;
                Digest = digest;
            }
        }

        private sealed class ModuleFlight
        {
            internal Command Command;
            internal ActiveScope Scope;
            internal long Epoch, GrantUntil;
            internal CancellationTokenSource Cancel;
            internal Task<bool> Loaded;
            internal Func<LiveModulePrepared, LiveModuleResult> Apply;
        }

        private readonly SortedDictionary<string, ActiveModule> activeModules = new SortedDictionary<string, ActiveModule>(StringComparer.Ordinal);
        private readonly Dictionary<string, ModuleFloor> moduleFloors = new Dictionary<string, ModuleFloor>(StringComparer.Ordinal);
        private readonly HashSet<string> quarantinedModuleTargets = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        private Func<string, CancellationToken, Task<LiveModulePrepared>> prepareModule;
        private Func<LiveModulePrepared, LiveRepairBuild[], CancellationToken, Task<bool>> loadModule;
        private Func<string, bool> withdrawModule;
        private Func<string, LiveModuleResult> readModule;
        private int moduleVersion;
        private long moduleGrantUntil;
        private ModuleFlight moduleFlight;
        private long modulesPrepared, modulesApplied, modulesWithdrawn, moduleRejects, moduleRevocations, moduleCleanupFailures;
        private long nextModuleMaintenance;
        private string rejectedModuleId;
        private bool moduleFloorExhausted;

        internal void ConfigureModules(Func<string, CancellationToken, Task<LiveModulePrepared>> prepare,
            Func<LiveModulePrepared, LiveRepairBuild[], CancellationToken, Task<bool>> load, Func<string, bool> withdraw,
            Func<string, LiveModuleResult> read)
        {
            prepareModule = prepare ?? throw new ArgumentNullException(nameof(prepare));
            loadModule = load ?? throw new ArgumentNullException(nameof(load));
            withdrawModule = withdraw ?? throw new ArgumentNullException(nameof(withdraw));
            readModule = read ?? throw new ArgumentNullException(nameof(read));
        }

        internal static bool IsModule(Command c) => c != null && (c.module != null ||
            !string.IsNullOrEmpty(c.moduleDigest) || !string.IsNullOrEmpty(c.moduleEnvelope));

        internal static bool SameModule(ModuleFields a, ModuleFields b) =>
            ReferenceEquals(a, b) || a != null && a.Same(b);

        internal ModuleRevision[] ActiveModuleRevisions()
        {
            var rows = new ModuleRevision[activeModules.Count];
            int index = 0;
            foreach (var row in activeModules)
                rows[index++] = new ModuleRevision
                {
                    id = row.Key, revision = row.Value.Fields.revision, digest = row.Value.Digest,
                    target = row.Value.Fields.target, Quarantined = row.Value.Quarantined
                };
            return rows;
        }

        internal bool ModuleLoading => moduleFlight != null;
        internal bool ModuleCleanupUnverified => quarantinedModuleTargets.Count != 0;

        private bool CanRunModuleCommand(Command c, Receipt receipt, long utc)
        {
            if (moduleVersion != ModuleProtocolVersion || !ReadyReceipt(receipt) || c.origin != "local" ||
                !LiveModule.ValidID(c.repairId) || !Hex(c.id, 32) || !Hex(c.moduleDigest, 64) || c.revision <= 0 ||
                c.expiresAt <= utc || c.expiresAt - utc > CommandSeconds || c.recipe != null ||
                !string.IsNullOrEmpty(c.recipeDigest))
                return false;
            activeModules.TryGetValue(c.repairId, out var active);
            if (c.operation == "withdraw")
                return c.module == null && c.moduleEnvelope == null && active != null && !active.Quarantined &&
                    active.Fields.revision == c.revision && active.Digest == c.moduleDigest;
            if (c.operation != "activate" || moduleFloorExhausted ||
                c.module == null || c.preparedModule == null ||
                c.module.expires <= utc || c.module.revoked || c.module.id != c.repairId || c.module.revision != c.revision ||
                c.moduleDigest != c.preparedModule.Digest || (active == null && activeModules.Count >= MaxModules) ||
                (active != null && (active.Quarantined || active.Fields.revision >= c.revision)) ||
                quarantinedModuleTargets.Contains(c.module.target))
                return false;
            if (moduleFloors.TryGetValue(c.repairId, out var floor))
            {
                if (c.revision <= floor.Revoked || c.revision < floor.Applied ||
                    (c.revision == floor.Applied && c.moduleDigest != floor.Digest))
                    return false;
            }
            else if (moduleFloors.Count >= MaxModuleFloors) return false;
            var m = c.module;
            return receipt.kit != null && Array.Exists(receipt.kit, row => row != null &&
                string.Equals(row.guid, m.target, StringComparison.OrdinalIgnoreCase) &&
                row.version == m.version && row.sha256 == m.sha256);
        }

        private async Task PrepareModuleOffer(Command command, Command previous, bool refresh,
            CancellationToken token)
        {
            if (!IsModule(command) || command.operation != "activate" || command.module == null ||
                !LiveModule.ValidID(command.repairId) || !Hex(command.moduleDigest, 64) ||
                string.IsNullOrEmpty(command.moduleEnvelope) || command.moduleEnvelope.Length > MaxModuleEnvelope)
                return;
            if (!refresh && previous?.preparedModule != null && previous.Same(command))
            {
                command.preparedModule = previous.preparedModule;
                return;
            }
            var prepared = await prepareModule(command.moduleEnvelope, token).ConfigureAwait(false);
            if (prepared != null && prepared.Digest == command.moduleDigest && command.module.Matches(prepared))
                command.preparedModule = prepared;
        }

        internal string BeginModuleCommit(Command command, LiveRepairBuild[] kit, long utc,
            Func<LiveModulePrepared, LiveModuleResult> apply)
        {
            if (!IsModule(command) || !authorizationReady || !CanRunModuleCommand(command, current, utc) ||
                !Fresh(Stopwatch.GetTimestamp()) || moduleGrantUntil <= utc)
                return "blocked";
            if (command.operation == "withdraw")
                return WithdrawOneModule(command.repairId, "approved withdrawal") ? "applied" : "blocked";
            if (apply == null || moduleFlight != null)
                return "blocked";
            long remaining = moduleGrantUntil * 1000 - DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
            if (remaining <= 0)
                return "blocked";

            // Assembly.Load may execute code. Start it only after the
            // authenticated desktop grant and local file/authority proof.
            var flight = new ModuleFlight
            {
                Command = command, Scope = scope, Epoch = authorizationEpoch,
                GrantUntil = moduleGrantUntil, Cancel = CancellationTokenSource.CreateLinkedTokenSource(stop.Token),
                Apply = apply
            };
            var token = flight.Cancel.Token;
            flight.Cancel.CancelAfter((int)Math.Min(remaining, GrantSeconds * 1000L));
            try { flight.Loaded = loadModule(command.preparedModule, kit, token); }
            catch (Exception)
            {
                flight.Cancel.Dispose();
                throw;
            }
            if (flight.Loaded == null)
            {
                flight.Cancel.Dispose();
                return "blocked";
            }
            moduleFlight = flight;
            return "module-loading";
        }

        private void CompleteModuleLoad(long now, long utc)
        {
            var flight = moduleFlight;
            if (flight == null)
                return;
            if (!ReferenceEquals(flight.Scope, scope) || flight.Epoch != authorizationEpoch || !authorizationReady ||
                !Fresh(now) || utc >= flight.GrantUntil || !CanRunModuleCommand(flight.Command, current, utc))
            {
                StopModuleLoad(now, "grant ended");
                return;
            }
            if (!flight.Loaded.IsCompleted)
                return;
            moduleFlight = null;
            bool ok = false;
            try
            {
                if (flight.Loaded.Status == TaskStatus.RanToCompletion && flight.Loaded.GetAwaiter().GetResult())
                {
                    var result = flight.Apply(flight.Command.preparedModule);
                    ok = result.State == "applied" && result.Revision == flight.Command.revision &&
                        result.Digest == flight.Command.moduleDigest;
                    if (ok)
                    {
                        var id = flight.Command.repairId;
                        activeModules[id] = new ActiveModule(flight.Command.module, result.Digest);
                        if (!moduleFloors.TryGetValue(id, out var floor))
                            moduleFloors[id] = floor = new ModuleFloor();
                        floor.Applied = flight.Command.revision;
                        floor.Digest = result.Digest;
                        modulesApplied++;
                        log.LogInfo("Signed local repair module applied. " + ModuleCounts());
                    }
                    else if (result.State == "quarantined")
                    {
                        QuarantineModuleTarget(flight.Command.module.target);
                    }
                }
                else if (flight.Loaded.IsFaulted)
                    _ = flight.Loaded.Exception;
            }
            catch (Exception) { ok = false; }
            finally { flight.Cancel.Dispose(); }
            FinishModuleLoad(flight.Command, ok, now);
        }

        private void StopModuleLoad(long now, string reason)
        {
            var flight = moduleFlight;
            if (flight == null)
                return;
            moduleFlight = null;
            flight.Cancel.Cancel();
            _ = flight.Loaded.ContinueWith(task =>
            {
                if (task.IsFaulted) _ = task.Exception;
                flight.Cancel.Dispose();
            }, TaskScheduler.Default);
            if (ReferenceEquals(flight.Scope, scope))
                FinishModuleLoad(flight.Command, false, now);
            log.LogInfo("Signed local repair module grant dropped. reason=" + reason + " " + ModuleCounts());
        }

        private void FinishModuleLoad(Command command, bool ok, long now)
        {
            if (ok) applied++;
            else { blocked++; moduleRejects++; }
            choice = new ActionChoice(command, "result", ok ? "applied" : "blocked");
            nextPoll = 0;
            intentDeadline = now + LeaseAge;
        }

        internal bool UndoModule(string id, int revision, string digest)
        {
            if (id == null || !activeModules.TryGetValue(id, out var active) || active.Fields.revision != revision ||
                active.Digest != digest)
                return false;
            if (IsModule(pending) && pending.repairId == id)
            {
                abandonedApproval = pending;
                pending = null;
                scopeDrops++;
            }
            if (IsModule(choice?.Command) && choice.Command.repairId == id && choice.Intent == "approve")
            {
                abandonedApproval = choice.Command;
                choice = null;
                scopeDrops++;
            }
            if (moduleFlight?.Command.repairId == id)
                StopModuleLoad(Stopwatch.GetTimestamp(), "local undo");
            return WithdrawOneModule(id, "local undo");
        }

        private bool WithdrawOneModule(string id, string reason)
        {
            if (!activeModules.TryGetValue(id, out var active)) return false;
            if (active.Quarantined) return false;
            if (!withdrawModule(id))
            {
                QuarantineModuleTarget(active.Fields.target);
                return false;
            }
            activeModules.Remove(id);
            modulesWithdrawn++;
            nextPoll = 0;
            log.LogInfo("Signed local repair module withdrawn. reason=" + reason + " " + ModuleCounts());
            return true;
        }

        private void WithdrawModuleScope(long now, string reason)
        {
            StopModuleLoad(now, reason);
            if (activeModules.Count == 0) return;
            foreach (var row in ActiveModuleRevisions())
                WithdrawOneModule(row.id, reason);
        }

        private void MaintainModules(long now, long utc)
        {
            if (activeModules.Count == 0 && moduleFlight == null) return;
            if (moduleVersion != ModuleProtocolVersion || !authorizationReady || !Fresh(now))
            {
                WithdrawModuleScope(now, "verification lost");
                return;
            }
            if (now < nextModuleMaintenance) return;
            nextModuleMaintenance = now + Stopwatch.Frequency / 4;
            foreach (var row in ActiveModuleRevisions())
            {
                var active = activeModules[row.id];
                if (active.Quarantined) continue;
                var result = readModule(row.id);
                if (result.State == "quarantined")
                {
                    QuarantineModuleTarget(active.Fields.target);
                }
                else if (result.State == "withdrawn")
                {
                    activeModules.Remove(row.id);
                    modulesWithdrawn++;
                    nextPoll = 0;
                }
                else if (active.Fields.expires <= utc)
                    WithdrawOneModule(row.id, "manifest expired");
            }
        }

        private bool ValidModuleRevocations(ModuleRevision[] rows)
        {
            if (rows == null) return true;
            if (rows.Length > MaxModules) return false;
            string previous = null;
            foreach (var row in rows)
            {
                if (row == null || !LiveModule.ValidID(row.id) || row.revision <= 0 || !string.IsNullOrEmpty(row.digest) ||
                    !string.IsNullOrEmpty(row.target) ||
                    string.CompareOrdinal(previous, row.id) >= 0)
                    return false;
                previous = row.id;
            }
            return true;
        }

        private void ObserveModuleProtocol(PollResult result, long now)
        {
            moduleVersion = result.ModuleVersion;
            if (moduleVersion != ModuleProtocolVersion)
            {
                WithdrawModuleScope(now, "desktop capability unavailable");
                return;
            }
            if (result.Reply.revokeModules == null) return;
            foreach (var row in result.Reply.revokeModules)
            {
                if (!moduleFloors.TryGetValue(row.id, out var floor))
                {
                    if (moduleFloors.Count >= MaxModuleFloors)
                    {
                        moduleFloorExhausted = true;
                        WithdrawModuleScope(now, "revocation bound reached");
                        moduleRejects++;
                        log.LogWarning("Signed repair module revocations exceeded the tracked limit. " + ModuleCounts());
                        return;
                    }
                    moduleFloors[row.id] = floor = new ModuleFloor();
                }
                if (row.revision <= floor.Revoked) continue;
                floor.Revoked = row.revision;
                moduleRevocations++;
                if (activeModules.TryGetValue(row.id, out var active) && active.Fields.revision <= floor.Revoked)
                    WithdrawOneModule(row.id, "signed revocation");
                log.LogInfo("Signed local repair module revocation observed. " + ModuleCounts());
            }
        }

        private string ModuleCounts() => $"modulePreparations={modulesPrepared} moduleApplications={modulesApplied} " +
            $"moduleWithdrawals={modulesWithdrawn} moduleRejects={moduleRejects} " +
            $"moduleRevocations={moduleRevocations} moduleCleanupFailures={moduleCleanupFailures}";

        private void QuarantineModuleTarget(string target)
        {
            foreach (var active in activeModules.Values)
                if (string.Equals(active.Fields.target, target, StringComparison.OrdinalIgnoreCase))
                    active.Quarantined = true;
            if (quarantinedModuleTargets.Add(target))
            {
                moduleCleanupFailures++;
                log.LogWarning("Signed local repair cleanup could not be verified. Restart Planet Crafter. " + ModuleCounts());
            }
        }

        private void RejectModuleOffer(Command command)
        {
            if (!IsModule(command) || !Hex(command.id, 32) || rejectedModuleId == command.id)
                return;
            rejectedModuleId = command.id;
            moduleRejects++;
            log.LogInfo("Signed local repair module offer could not be verified for this game. " + ModuleCounts());
        }
    }
}

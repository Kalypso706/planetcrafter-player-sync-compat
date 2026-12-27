using System;
using System.Collections.Generic;
using System.IO;
using System.Reflection;
using System.Threading;
using System.Threading.Tasks;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Logging;

namespace PlanetCrafterPlayerSync
{
    internal sealed class LiveModulePrepared
    {
        internal readonly LiveModule Manifest;
        internal readonly string Digest;
        private readonly byte[] bytes;
        private Task<bool> loading;
        private IPlayerSyncRepairModule implementation;
        private object approvedTarget;

        internal LiveModulePrepared(LiveModule manifest, string digest, byte[] bytes)
        {
            Manifest = manifest;
            Digest = digest;
            this.bytes = bytes;
        }

        // Only called after an in-game approval and matching desktop grant.
        // Module initialization is execution and therefore part of this step.
        internal Task<bool> LoadApproved(object targetInstance, CancellationToken stop, Action rejected)
        {
            lock (this)
            {
                if (loading != null && !ReferenceEquals(approvedTarget, targetInstance)) return Task.FromResult(false);
                approvedTarget = targetInstance;
                return loading ??= Task.Run(() =>
                {
                    if (Manifest.revoked) return !stop.IsCancellationRequested;
                    if (stop.IsCancellationRequested || !Manifest.Fresh(DateTimeOffset.UtcNow.ToUnixTimeSeconds()))
                        return false;
                    try
                    {
                        Assembly assembly = LiveModuleAssemblies.Load(Manifest.moduleSha256, bytes, stop);
                        if (stop.IsCancellationRequested || assembly == null) return false;
                        var entry = assembly.GetType(Manifest.entry, throwOnError: false, ignoreCase: false);
                        if (entry?.Assembly != assembly || !entry.IsPublic || !entry.IsClass || entry.IsAbstract ||
                            entry.ContainsGenericParameters || !typeof(IPlayerSyncRepairModule).IsAssignableFrom(entry) ||
                            entry.GetConstructor(Type.EmptyTypes) == null)
                            throw new InvalidDataException("Signed module does not implement the configured repair SDK entry.");
                        var instance = (IPlayerSyncRepairModule)Activator.CreateInstance(entry);
                        if (stop.IsCancellationRequested) return false;
                        Volatile.Write(ref implementation, instance);
                        return true;
                    }
                    catch (Exception)
                    {
                        rejected();
                        return false;
                    }
                });
            }
        }

        internal IPlayerSyncRepairModule Implementation => Volatile.Read(ref implementation);
        internal object ApprovedTarget => approvedTarget;
    }

    internal static class LiveModuleAssemblies
    {
        // Unity Mono cannot unload a single assembly. Count attempts for
        // the process, including failures, so replacing the bridge instance
        // cannot reset this budget. The load gate runs only on workers.
        internal const int LifetimeLimit = 12;
        private static readonly Dictionary<string, Assembly> Loaded = new Dictionary<string, Assembly>(StringComparer.Ordinal);

        internal static Assembly Load(string digest, byte[] bytes, CancellationToken stop)
        {
            lock (Loaded)
            {
                stop.ThrowIfCancellationRequested();
                if (Loaded.TryGetValue(digest, out var prior)) return prior;
                if (Loaded.Count >= LifetimeLimit)
                    throw new InvalidOperationException("The live module assembly limit requires a game restart.");
                Loaded.Add(digest, null);
                return Loaded[digest] = Assembly.Load(bytes);
            }
        }
    }

    internal readonly struct LiveModuleResult
    {
        internal readonly string State, Reason, Digest;
        internal readonly int Revision;

        internal LiveModuleResult(string state, string reason, LiveModulePrepared prepared)
        {
            State = state;
            Reason = reason;
            Revision = prepared.Manifest.revision;
            Digest = prepared.Digest;
        }
    }

    internal sealed class LiveModuleRuntime
    {
        private const int SlotLimit = 48;
        internal const int ActiveLimit = 8;
        private static readonly HashSet<string> QuarantinedTargets = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        private readonly string root;
        private readonly Func<string, string, Guid, string> loadedHash;
        private readonly ManualLogSource log;
        private readonly LiveModuleVerifier verifier;
        private readonly Dictionary<string, RepairSlot> slots = new Dictionary<string, RepairSlot>(StringComparer.Ordinal);
        private long preparedCount, rejectedPrepare, rejectedLoad, appliedCount, restoredCount, withdrawnCount, quarantineCount;
        private long nextVerify;
        internal string LoadProblem { get; private set; }

        private sealed class RepairSlot
        {
            internal string Target, HighestDigest;
            internal int HighestRevision;
            internal LiveModuleResult Result;
            internal ActiveRepair Active;
        }

        private sealed class ActiveRepair
        {
            internal readonly LiveModulePrepared Prepared;
            internal readonly PlayerSyncRepairContext Target;
            internal IPlayerSyncRepairModule Implementation => Prepared.Implementation;

            internal ActiveRepair(LiveModulePrepared prepared, PlayerSyncRepairContext target)
            {
                Prepared = prepared;
                Target = target;
            }
        }

        internal LiveModuleRuntime(string bepinexRoot, Func<string, string, Guid, string> loadedHash, ManualLogSource log)
            : this(bepinexRoot, loadedHash, log, new LiveModuleVerifier()) { }

        internal LiveModuleRuntime(string bepinexRoot, Func<string, string, Guid, string> loadedHash, ManualLogSource log,
            LiveModuleVerifier verifier)
        {
            root = bepinexRoot;
            this.loadedHash = loadedHash;
            this.log = log;
            this.verifier = verifier;
        }

        internal Task<LiveModulePrepared> Prepare(string envelope, CancellationToken stop) => Task.Run(() =>
        {
            try
            {
                stop.ThrowIfCancellationRequested();
                var manifest = verifier.Verify(envelope, DateTimeOffset.UtcNow.ToUnixTimeSeconds(), out string digest);
                byte[] bytes = manifest.revoked ? null : ReadModule(manifest, stop);
                stop.ThrowIfCancellationRequested();
                Interlocked.Increment(ref preparedCount);
                return new LiveModulePrepared(manifest, digest, bytes);
            }
            catch (Exception)
            {
                Interlocked.Increment(ref rejectedPrepare);
                return null;
            }
        });

        private byte[] ReadModule(LiveModule manifest, CancellationToken stop)
        {
            string local = Path.Combine(root, "PlayerSync");
            string directory = Path.Combine(local, "repair-modules");
            string file = Path.Combine(directory, manifest.moduleSha256 + ".dll");
            CheckLocal(local, directory, file);
            using var stream = new FileStream(file, FileMode.Open, FileAccess.Read, FileShare.Read);
            long length = stream.Length;
            if (length <= 0 || length > LiveModuleVerifier.MaxDLLBytes)
                throw new InvalidDataException("Live module DLL size is outside bounds.");
            var bytes = new byte[(int)length];
            for (int offset = 0; offset < bytes.Length;)
            {
                stop.ThrowIfCancellationRequested();
                int count = stream.Read(bytes, offset, bytes.Length - offset);
                if (count <= 0) throw new EndOfStreamException();
                offset += count;
            }
            if (stream.ReadByte() != -1 || stream.Length != length ||
                LiveModuleVerifier.Hash(bytes) != manifest.moduleSha256)
                throw new InvalidDataException("Live module DLL checksum did not verify.");
            CheckLocal(local, directory, file);
            return bytes;
        }

        private static void CheckLocal(string local, string directory, string file)
        {
            const FileAttributes kinds = FileAttributes.Directory | FileAttributes.ReparsePoint;
            if ((File.GetAttributes(local) & kinds) != FileAttributes.Directory ||
                (File.GetAttributes(directory) & kinds) != FileAttributes.Directory ||
                (File.GetAttributes(file) & kinds) != 0)
                throw new InvalidDataException("Live module sidecar must be an ordinary local file.");
        }

        internal Task<bool> LoadApproved(LiveModulePrepared prepared, LiveRepairBuild[] kit, CancellationToken stop)
        {
            LoadProblem = "";
            Task<bool> Reject(string reason)
            {
                LoadProblem = reason;
                Interlocked.Increment(ref rejectedLoad);
                return Task.FromResult(false);
            }
            if (prepared == null || stop.IsCancellationRequested) return Reject("stopped");
            var manifest = prepared.Manifest;
            if (QuarantinedTargets.Contains(manifest.target)) return Reject("cleanup-unverified");
            if (slots.TryGetValue(manifest.id, out var slot) && !AllowedRevision(slot, prepared))
                return Reject("stale-or-conflicting");
            if (slot == null && slots.Count >= SlotLimit) return Reject("repair-limit");
            if (manifest.revoked) return Task.FromResult(true);
            string capacity = Capacity(slot, manifest.target);
            if (capacity != null) return Reject(capacity);
            var target = Resolve(manifest, kit);
            if (target == null) return Reject("target-unverified");
            return prepared.LoadApproved(target.TargetInstance, stop, () => Interlocked.Increment(ref rejectedLoad));
        }

        // All operations below belong to Unity's thread. Assembly and
        // instance construction, signature checks and disk reads precede them.
        internal LiveModuleResult Apply(LiveModulePrepared prepared, LiveRepairBuild[] kit, long utc)
        {
            if (prepared == null) return default;
            var manifest = prepared.Manifest;
            LiveModuleResult Block(string reason) => new LiveModuleResult("blocked", reason, prepared);
            if (!manifest.Fresh(utc)) return Block("expired");
            if (QuarantinedTargets.Contains(manifest.target))
                return new LiveModuleResult("quarantined", "cleanup-unverified", prepared);
            if (!slots.TryGetValue(manifest.id, out var slot))
            {
                if (slots.Count >= SlotLimit) return Block("repair-limit");
                slots.Add(manifest.id, slot = new RepairSlot { Target = manifest.target });
            }
            if (!AllowedRevision(slot, prepared)) return Block("stale-or-conflicting");
            if (manifest.revoked)
            {
                Advance(slot, prepared);
                if (!Retire(slot, "revoked")) return slot.Result;
                return Record(slot, "withdrawn", "revoked", prepared);
            }
            if (prepared.Implementation == null) return Block("module-not-loaded");
            var current = Resolve(manifest, kit);
            if (current == null || !ReferenceEquals(prepared.ApprovedTarget, current.TargetInstance))
                return Block("target-unverified");
            string capacity = Capacity(slot, manifest.target);
            if (capacity != null) return Block(capacity);
            var previous = slot.Active;
            if (previous?.Prepared.Digest == prepared.Digest &&
                ReferenceEquals(previous.Target.TargetInstance, current.TargetInstance) && Verified(previous))
                return slot.Result;

            Advance(slot, prepared);
            if (!Retire(slot, "replacement")) return slot.Result;
            var repair = new ActiveRepair(prepared, current);
            if (ApplyAndVerify(repair))
            {
                slot.Active = repair;
                appliedCount++;
                return Record(slot, "applied", "verified", prepared);
            }
            if (!UndoAndVerify(repair))
                return Quarantine(slot, repair);
            if (previous != null && previous.Prepared.Manifest.Fresh(utc) &&
                ReferenceEquals(previous.Target.TargetInstance, Resolve(previous.Prepared.Manifest, kit)?.TargetInstance))
            {
                if (ApplyAndVerify(previous))
                {
                    slot.Active = previous;
                    restoredCount++;
                    Record(slot, "applied", "previous-restored", previous.Prepared);
                    return Block("replacement-failed-previous-restored");
                }
                if (!UndoAndVerify(previous)) return Quarantine(slot, previous);
            }
            return Record(slot, "blocked", "application-unverified", prepared);
        }

        private string Capacity(RepairSlot selected, string target)
        {
            int active = 0;
            foreach (var other in slots.Values)
            {
                if (other.Active == null) continue;
                active++;
                if (!ReferenceEquals(other, selected) && string.Equals(other.Target, target, StringComparison.OrdinalIgnoreCase))
                    return "target-busy";
            }
            return selected?.Active == null && active >= ActiveLimit ? "active-limit" : null;
        }

        private static void Advance(RepairSlot slot, LiveModulePrepared prepared)
        {
            slot.HighestRevision = prepared.Manifest.revision;
            slot.HighestDigest = prepared.Digest;
        }

        private static bool AllowedRevision(RepairSlot slot, LiveModulePrepared prepared)
        {
            var manifest = prepared.Manifest;
            return string.Equals(slot.Target, manifest.target, StringComparison.OrdinalIgnoreCase) &&
                (manifest.revision > slot.HighestRevision ||
                 manifest.revision == slot.HighestRevision && prepared.Digest == slot.HighestDigest);
        }

        internal LiveModuleResult GetResult(string id) =>
            id != null && slots.TryGetValue(id, out var slot) ? slot.Result : default;

        internal bool Withdraw(string id) =>
            id == null || !slots.TryGetValue(id, out var slot) || Retire(slot, "local-undo");

        internal bool WithdrawAll()
        {
            bool complete = true;
            foreach (var slot in slots.Values) complete &= Retire(slot, "scope-ended");
            return complete;
        }

        internal void Tick(LiveRepairBuild[] kit, long utc)
        {
            if (utc < nextVerify - 2) nextVerify = 0;
            bool periodic = utc >= nextVerify;
            if (periodic) nextVerify = utc + 1;
            foreach (var slot in slots.Values)
            {
                var repair = slot.Active;
                if (repair == null || slot.Result.State == "quarantined") continue;
                var manifest = repair.Prepared.Manifest;
                if (!manifest.Fresh(utc))
                {
                    Retire(slot, "expired");
                    continue;
                }
                if (!ReferenceEquals(repair.Target.TargetInstance, Resolve(manifest, kit)?.TargetInstance))
                {
                    Retire(slot, "verification-lost");
                    continue;
                }
                if (periodic && !Verified(repair)) Retire(slot, "readback-failed");
            }
        }

        private PlayerSyncRepairContext Resolve(LiveModule manifest, LiveRepairBuild[] kit)
        {
            try
            {
                if (kit == null || loadedHash == null || Chainloader.PluginInfos.Count > 512) return null;
                PluginInfo info = null;
                foreach (var plugin in Chainloader.PluginInfos.Values)
                {
                    if (!string.Equals(plugin?.Metadata?.GUID, manifest.target, StringComparison.OrdinalIgnoreCase)) continue;
                    if (info != null) return null;
                    info = plugin;
                }
                if (info == null || !info.Instance || !info.Instance.isActiveAndEnabled ||
                    info.Metadata.Version.ToString() != manifest.version) return null;
                bool found = false;
                foreach (var entry in kit)
                {
                    if (!string.Equals(entry?.guid, manifest.target, StringComparison.OrdinalIgnoreCase)) continue;
                    if (found || entry.version != manifest.version || entry.sha256 != manifest.sha256) return null;
                    found = true;
                }
                if (!found) return null;
                var instance = info.Instance;
                var assembly = instance.GetType().Assembly;
                if (loadedHash(info.Metadata.GUID, manifest.version, assembly.ManifestModule.ModuleVersionId) != manifest.sha256)
                    return null;
                return new PlayerSyncRepairContext(manifest.target, manifest.version, manifest.sha256, instance, assembly);
            }
            catch (Exception) { return null; }
        }

        private static bool ApplyAndVerify(ActiveRepair repair)
        {
            try
            {
                repair.Implementation.Apply(repair.Target);
                return repair.Implementation.VerifyApplied(repair.Target);
            }
            catch (Exception) { return false; }
        }

        private static bool Verified(ActiveRepair repair)
        {
            try { return repair.Implementation.VerifyApplied(repair.Target); }
            catch (Exception) { return false; }
        }

        private static bool UndoAndVerify(ActiveRepair repair)
        {
            try
            {
                repair.Implementation.Undo(repair.Target);
                return repair.Implementation.VerifyUndone(repair.Target);
            }
            catch (Exception) { return false; }
        }

        private bool Retire(RepairSlot slot, string reason)
        {
            if (slot.Result.State == "quarantined") return false;
            var prior = slot.Active;
            if (prior == null) return true;
            if (!UndoAndVerify(prior))
            {
                Quarantine(slot, prior);
                return false;
            }
            slot.Active = null;
            withdrawnCount++;
            Record(slot, "withdrawn", reason, prior.Prepared);
            return true;
        }

        private LiveModuleResult Quarantine(RepairSlot slot, ActiveRepair repair)
        {
            QuarantinedTargets.Add(slot.Target);
            quarantineCount++;
            slot.Active = repair;
            return Record(slot, "quarantined", "cleanup-unverified", repair.Prepared);
        }

        private LiveModuleResult Record(RepairSlot slot, string state, string reason, LiveModulePrepared prepared)
        {
            var result = new LiveModuleResult(state, reason, prepared);
            slot.Result = result;
            string counters = $"verified={Interlocked.Read(ref preparedCount)} prepareRejected={Interlocked.Read(ref rejectedPrepare)} " +
                $"loadRejected={Interlocked.Read(ref rejectedLoad)} applied={appliedCount} withdrawn={withdrawnCount} " +
                $"restored={restoredCount} quarantined={quarantineCount}";
            string message = $"Live module update. state={state} reason={reason} revision={result.Revision} {counters}";
            if (state == "quarantined" || state == "blocked") log?.LogWarning(message);
            else log?.LogInfo(message);
            return result;
        }
    }
}

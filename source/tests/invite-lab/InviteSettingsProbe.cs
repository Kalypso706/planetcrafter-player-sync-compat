using System;
using System.IO;
using System.Linq;
using System.Reflection;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Threading.Tasks;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using Microsoft.Win32.SafeHandles;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.SceneManagement;

namespace PlanetCrafterPlayerSyncLab
{
    // Built separately from every production bridge and package.
    [BepInPlugin("local.planetcrafter.playersync.lab.invite", "Player Sync invitation lab", "1.0.0")]
    [BepInDependency(BridgeId)]
    [BepInDependency(VendorId)]
    public sealed class InviteSettingsProbe : BaseUnityPlugin
    {
        private const string BridgeId = "local.planetcrafter.playersync";
        private const string VendorId = "com.frozenshtoldts.inventorystacking";
        private const string VendorVersion = "2.0.7";
        private const string VendorHash = "72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184";
        private const string LaunchArgument = "-psInviteSettingsProbe";
        private const string StageName = "pslab26pinvite";
        private const string VendorConfigName = VendorId + ".cfg";
        private const string Namespace = "PlanetCrafterPlayerSync.";
        private const BindingFlags Instance = BindingFlags.Instance | BindingFlags.Public | BindingFlags.NonPublic;
        private const BindingFlags Static = BindingFlags.Static | BindingFlags.Public | BindingFlags.NonPublic;
        private static readonly Guid ReviewedModule = new Guid("9d79134e-7ea7-4466-a646-8f9ebbe003d6");
        private static readonly ConfigDefinition[] Keys =
        {
            new ConfigDefinition("General", "MaxStackSize"),
            new ConfigDefinition("Drones", "DroneItemsPerTrip"),
            new ConfigDefinition("RemoteCraft", "RemoteCraftRadius")
        };
        private static readonly object[] Before = { 100, 1, 175f };
        private static readonly object[] After = { 200, 100, 500f };
        private static readonly ConfigDefinition DriftKey = new ConfigDefinition("RemoteCraft", "RemoteCraftEnabled");
        private static readonly byte[] NativePayload = Encoding.ASCII.GetBytes("PrivateInviteProbe|0");

        private enum Phase { Startup, ReadingConfig, Applying, Saving, DriftRecovery, DriftDisk, Restored, Done }
        private enum Result { Passed, Stage, Preferences, Menu, Binary, Baseline, Admission, Proof, Effective, Save, Drift, Restore, Timeout, Unexpected }
        private Phase phase;
        private bool armed;
        private float deadline, nextCheck;
        private BaseUnityPlugin bridge, vendor;
        private Assembly bridgeAssembly;
        private ConfigFile savedConfig;
        private string configPath, before, after, nonce, desiredDigest;
        private bool share;
        private object inventory, overlay, pending, context, baseline, expectedHost;
        private MethodInfo receive, tick, independentStart, nativeBuild, nativeCheck, vector;
        private PropertyInfo current, proof;
        private ConfigEntryBase[] registered;
        private FieldInfo[] runtimeFields;
        private FieldInfo driftField;
        private ConfigEntry<bool> registeredFlag, detachedFlag;
        private bool checkDrift, originalFlag;
        private Task<DiskProof> disk;
        private string initialDigest, savedDigest;
        private int pid, verified, baselineReads, activeProofs, effectiveReads, rejectedBaseline, admitted,
            saved, byteStable, restored, restoredBaseline, rejectedHostAfterRelease, processStable;
        private int driftRead, driftProofWithdrawn, driftAdmissionRejected, driftRecovered, driftDiskStable;

        private sealed class DiskProof
        {
            internal bool Safe, Personal;
            internal string Digest;
            internal ConfigEntry<bool> DetachedFlag;
        }

        private void Awake()
        {
            var args = Environment.GetCommandLineArgs();
            int index = Array.IndexOf(args, LaunchArgument);
            if (index < 0)
            {
                phase = Phase.Done;
                return;
            }
            armed = true;
            try
            {
                if (Array.LastIndexOf(args, LaunchArgument) != index || !IsPrivateRoot())
                {
                    Finish(Result.Stage);
                    return;
                }
                pid = CurrentProcessId();
                deadline = Time.realtimeSinceStartup + 240f;
            }
            catch (Exception) { Finish(Result.Unexpected); }
        }

        private bool IsPrivateRoot()
        {
            if (Environment.OSVersion.Platform != PlatformID.Win32NT) return false;
            var expectedRoot = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), StageName, "BepInEx");
            var actualRoot = Path.GetFullPath(Paths.BepInExRootPath);
            if (string.Equals(actualRoot, expectedRoot, StringComparison.OrdinalIgnoreCase)) return true;
            foreach (char run in new[] { '2', '3' })
            {
                var driftRoot = Path.Combine(Path.GetDirectoryName(Path.GetDirectoryName(expectedRoot)), StageName + run, "BepInEx");
                if (!string.Equals(actualRoot, driftRoot, StringComparison.OrdinalIgnoreCase)) continue;
                checkDrift = true;
                return true;
            }
            return false;
        }

        private void Update()
        {
            if (!armed || phase == Phase.Done) return;
            float now = Time.realtimeSinceStartup;
            if (now < nextCheck) return;
            nextCheck = now + 0.2f;
            try
            {
                if (now > deadline) { Finish(Result.Timeout); return; }
                if (phase == Phase.Startup && !IdleMenu()) return;
                if (!IdleMenu()) { Finish(Result.Menu); return; }
                if (phase == Phase.Startup)
                {
                    Prepare(now);
                    return;
                }
                if (!SafePreferences() || Read<bool>(inventory, "ShareManifest") != share)
                {
                    Finish(Result.Preferences);
                    return;
                }
                long utc = DateTimeOffset.UtcNow.ToUnixTimeSeconds();
                if (phase == Phase.ReadingConfig && disk.IsCompleted)
                {
                    if (!disk.GetAwaiter().GetResult().Safe || !disk.Result.Personal)
                    {
                        Finish(Result.Baseline);
                        return;
                    }
                    initialDigest = disk.Result.Digest;
                    detachedFlag = disk.Result.DetachedFlag;
                    SendOffer(now, utc);
                }
                else if (phase == Phase.Applying || phase == Phase.Saving)
                {
                    TickOverlay(now, utc);
                    if (phase == Phase.Applying) CheckProof();
                    else if (disk.IsCompleted) CheckSaved(now, utc);
                }
                else if (phase == Phase.DriftRecovery)
                {
                    TickOverlay(now, utc);
                    CheckDriftRecovery();
                }
                else if (phase == Phase.DriftDisk && disk.IsCompleted)
                {
                    CheckDriftDisk();
                }
                else if (phase == Phase.Restored)
                {
                    CheckRestored();
                }
            }
            catch (Exception) { Finish(Result.Unexpected); }
        }

        private void Prepare(float now)
        {
            if (!Chainloader.PluginInfos.TryGetValue(BridgeId, out var bridgeInfo) ||
                !Chainloader.PluginInfos.TryGetValue(VendorId, out var vendorInfo) ||
                !bridgeInfo.Instance || !vendorInfo.Instance || vendorInfo.Metadata.Version.ToString() != VendorVersion ||
                vendorInfo.Instance.GetType().Assembly.ManifestModule.ModuleVersionId != ReviewedModule)
            {
                Finish(Result.Binary);
                return;
            }
            bridge = bridgeInfo.Instance;
            vendor = vendorInfo.Instance;
            if (!SafePreferences()) { Finish(Result.Preferences); return; }
            inventory = Read<object>(bridge, "sessionInventory");
            if (inventory == null) return;
            current = inventory.GetType().GetProperty("Current", Instance);
            var snapshot = current.GetValue(inventory);
            if (!Read<bool>(snapshot, "Ready") || !Read<bool>(inventory, "InviteSettingsVerified")) return;

            var row = FindVendorRow(snapshot);
            if (row == null || Read<string>(row, "Hash") != VendorHash || Read<string>(row, "Version") != VendorVersion)
            {
                Finish(Result.Binary);
                return;
            }
            verified++;
            savedConfig = vendor.Config;
            configPath = Path.GetFullPath(savedConfig.ConfigFilePath);
            if (!string.Equals(configPath, Path.Combine(Paths.BepInExRootPath, "config", VendorConfigName),
                StringComparison.OrdinalIgnoreCase))
            {
                Finish(Result.Stage);
                return;
            }
            bridgeAssembly = bridge.GetType().Assembly;
            vector = Method(Type("SessionSettings"), "Vector", Static, 3);
            nativeBuild = Method(Type("SessionPolicy"), "Build", Static, 2);
            nativeCheck = Method(Type("SessionPolicy"), "Check", Static, 2);
            if (!Read<bool>(snapshot, "Enforce") || !CaptureOriginalReferences() || !PrepareVectors(row) ||
                (checkDrift && !CaptureDriftFlag()))
            {
                Finish(Result.Baseline);
                return;
            }
            share = Read<bool>(inventory, "ShareManifest");
            baseline = snapshot;
            expectedHost = CloneReplacingRow(snapshot, row);
            if (!SettingsMismatch(snapshot, expectedHost))
            {
                Finish(Result.Admission);
                return;
            }
            rejectedBaseline++;
            baselineReads++;
            phase = Phase.ReadingConfig;
            deadline = now + 70f;
            bool? flip = checkDrift ? !originalFlag : null;
            disk = Task.Run(() => ReadPrivateConfig(configPath, null, flip));
        }

        private bool CaptureOriginalReferences()
        {
            registered = new ConfigEntryBase[Keys.Length];
            runtimeFields = new FieldInfo[Keys.Length];
            for (int i = 0; i < Keys.Length; i++)
            {
                if (!savedConfig.ContainsKey(Keys[i])) return false;
                registered[i] = savedConfig[Keys[i]];
                if (!Equals(registered[i].BoxedValue, Before[i])) return false;
                runtimeFields[i] = FindRuntimeField(registered[i]);
                if (runtimeFields[i] == null) return false;
            }
            return true;
        }

        private FieldInfo FindRuntimeField(ConfigEntryBase entry)
        {
            var matches = vendor.GetType().GetFields(Static | BindingFlags.DeclaredOnly)
                .Where(field => !field.IsInitOnly && field.FieldType == entry.GetType() &&
                    ReferenceEquals(field.GetValue(null), entry)).ToArray();
            return matches.Length == 1 ? matches[0] : null;
        }

        private bool CaptureDriftFlag()
        {
            if (!savedConfig.ContainsKey(DriftKey) || !(savedConfig[DriftKey] is ConfigEntry<bool> flag)) return false;
            registeredFlag = flag;
            originalFlag = flag.Value;
            driftField = FindRuntimeField(flag);
            return driftField != null;
        }

        private bool PrepareVectors(object row)
        {
            var policy = Type("SteamInviteSettingsPolicy");
            var schema = policy.GetField("Schema", Static).GetValue(null);
            var schemaPolicy = Type("SessionSettingPolicy");
            var decode = Method(schemaPolicy, "Decode", Static, 2);
            var encode = Method(schemaPolicy, "Encode", Static, 2);
            before = OriginalVector();
            if (before == null || before != Read<string>(row, "Suggestion") ||
                Digest(before) != Read<string>(row, "Settings"))
                return false;
            var values = (object[])decode.Invoke(null, new[] { schema, before });
            if (values == null || values.Length != 5) return false;
            values[0] = After[0];
            values[1] = After[1];
            values[4] = After[2];
            after = (string)encode.Invoke(null, new[] { schema, values });
            if (after == null) return false;
            desiredDigest = Digest(after);
            return true;
        }

        private object CloneReplacingRow(object snapshot, object row)
        {
            var clone = Method(typeof(object), "MemberwiseClone", Instance, 0);
            var host = clone.Invoke(snapshot, null);
            var expectedRow = clone.Invoke(row, null);
            Put(expectedRow, "Settings", desiredDigest);
            Put(expectedRow, "Suggestion", after);
            var rows = (Array)Read<Array>(snapshot, "Entries").Clone();
            for (int i = 0; i < rows.Length; i++)
                if (ReferenceEquals(rows.GetValue(i), row)) rows.SetValue(expectedRow, i);
            Put(host, "Entries", rows);
            return host;
        }

        private void SendOffer(float now, long utc)
        {
            // The only synthetic data are this invitation and the expected host manifest.
            // The production lease does the binary verification, swap and readback.
            var overlayType = Type("SteamInviteSettings");
            var constructor = overlayType.GetConstructors(Instance).Single(ctor => ctor.GetParameters().Length == 2);
            overlay = constructor.Invoke(new[] { inventory, Logger });
            receive = Method(overlayType, "Receive", Instance, 7);
            tick = Method(overlayType, "Tick", Instance, 6);
            independentStart = Method(overlayType, "IndependentStart", Instance, 0);
            proof = overlayType.GetProperty("Proof", Instance) ?? throw new MissingMemberException();
            string session = new string('1', 32), id = new string('2', 32), connect = "AA0000";
            string peer = "76561198000000000";
            nonce = new string('3', 32);
            pending = New("SteamInvitePolicy+Ticket", ("id", id), ("peer", peer), ("connect", connect));
            context = New("SteamInviteContext+HostContext", ("world", "other"), ("phase", "menu"), ("share", share));
            var request = New("SteamInviteContext+Request",
                ("settingsCapable", true), ("pending", pending), ("context", context), ("session", session));
            string target = (string)Method(Type("SteamInviteContext"), "TargetDigest", Static, 1).Invoke(null, new[] { connect });
            var command = New("SteamInviteSettingsCommand", ("action", "apply"), ("id", id), ("nonce", nonce),
                ("peer", peer), ("session", session), ("target", target), ("manifest", new string('4', 64)),
                ("generation", new string('5', 32)), ("before", before), ("after", after), ("share", share), ("expires", utc + 65L));
            receive.Invoke(overlay, new[] { command, request, pending, true, share, now, utc });
            phase = Phase.Applying;
            deadline = now + 64f;
        }

        private void CheckProof()
        {
            var observation = proof.GetValue(overlay);
            if (observation == null) return;
            string status = Read<string>(observation, "status");
            if (status is "failed" or "released") { Finish(Result.Proof); return; }
            if (status != "active") return;
            if (Read<string>(observation, "nonce") != nonce || Read<string>(observation, "effective") != desiredDigest)
            {
                Finish(Result.Proof);
                return;
            }
            activeProofs++;
            if (!CheckReferences(active: true) || !ReadEffective(after, desiredDigest))
            {
                Finish(Result.Effective);
                return;
            }
            effectiveReads++;
            if (!Approved(current.GetValue(inventory), expectedHost))
            {
                Finish(Result.Admission);
                return;
            }
            admitted++;
            phase = Phase.Saving;
            disk = Task.Run(() => ReadPrivateConfig(configPath, savedConfig));
        }

        private void TickOverlay(float now, long utc) =>
            tick.Invoke(overlay, new[] { pending, context, true, NetworkManager.Singleton, now, utc });

        private void CheckSaved(float now, long utc)
        {
            var result = disk.GetAwaiter().GetResult();
            if (!result.Safe || !result.Personal || !CheckReferences(active: true) ||
                !ReadEffective(after, desiredDigest) || !Approved(current.GetValue(inventory), expectedHost))
            {
                Finish(Result.Save);
                return;
            }
            saved++;
            byteStable = result.Digest == initialDigest ? 1 : 0;
            savedDigest = result.Digest;
            if (checkDrift)
            {
                if (!CheckDrift(now, utc)) { Finish(Result.Drift); return; }
                phase = Phase.DriftRecovery;
                return;
            }
            ReleaseOverlay();
        }

        private bool CheckDrift(float now, long utc)
        {
            if (detachedFlag == null || detachedFlag.Value == originalFlag ||
                !ReferenceEquals(driftField.GetValue(null), registeredFlag) ||
                !ReferenceEquals(savedConfig[DriftKey], registeredFlag))
                return false;
            driftField.SetValue(null, detachedFlag);
            try
            {
                TickOverlay(now, utc);
                if (!ReferenceEquals(driftField.GetValue(null), detachedFlag) || !CheckReferences(active: true) ||
                    !ReferenceEquals(savedConfig[DriftKey], registeredFlag) || registeredFlag.Value != originalFlag)
                    return false;
                driftRead++;
                var snapshot = current.GetValue(inventory);
                var row = FindVendorRow(snapshot);
                if (Read<bool>(snapshot, "Ready") || proof.GetValue(overlay) != null ||
                    !string.IsNullOrEmpty(row == null ? null : Read<string>(row, "Settings")) ||
                    !string.IsNullOrEmpty(row == null ? null : Read<string>(row, "Suggestion")))
                    return false;
                driftProofWithdrawn++;
                if (Approved(snapshot, expectedHost)) return false;
                driftAdmissionRejected++;
                return true;
            }
            finally
            {
                if (ReferenceEquals(driftField.GetValue(null), detachedFlag))
                    driftField.SetValue(null, registeredFlag);
            }
        }

        private void CheckDriftRecovery()
        {
            var observation = proof.GetValue(overlay);
            if (!ReferenceEquals(driftField.GetValue(null), registeredFlag) || registeredFlag.Value != originalFlag ||
                !CheckReferences(active: true) || !ReadEffective(after, desiredDigest) ||
                observation == null || Read<string>(observation, "status") != "active" ||
                Read<string>(observation, "nonce") != nonce || Read<string>(observation, "effective") != desiredDigest ||
                !Approved(current.GetValue(inventory), expectedHost))
            {
                Finish(Result.Drift);
                return;
            }
            driftRecovered++;
            phase = Phase.DriftDisk;
            disk = Task.Run(() => ReadPrivateConfig(configPath, null));
        }

        private void CheckDriftDisk()
        {
            var result = disk.GetAwaiter().GetResult();
            if (!result.Safe || !result.Personal || result.Digest != savedDigest)
            {
                Finish(Result.Drift);
                return;
            }
            driftDiskStable++;
            ReleaseOverlay();
        }

        private void ReleaseOverlay()
        {
            independentStart.Invoke(overlay, null);
            phase = Phase.Restored;
        }

        private void CheckRestored()
        {
            var observation = proof.GetValue(overlay);
            if (!CheckReferences(active: false) || !ReadEffective(before, Digest(before)) ||
                observation == null || Read<string>(observation, "nonce") != nonce ||
                Read<string>(observation, "status") != "released")
            {
                Finish(Result.Restore);
                return;
            }
            restored++;
            var restoredSnapshot = current.GetValue(inventory);
            if (!Approved(restoredSnapshot, baseline) || !SettingsMismatch(restoredSnapshot, expectedHost))
            {
                Finish(Result.Admission);
                return;
            }
            restoredBaseline++;
            rejectedHostAfterRelease++;
            processStable = SameProcess() ? 1 : 0;
            Finish(processStable == 1 ? Result.Passed : Result.Restore);
        }

        private bool CheckReferences(bool active)
        {
            if (!ReferenceEquals(savedConfig, vendor.Config) || OriginalVector() != before) return false;
            for (int i = 0; i < runtimeFields.Length; i++)
            {
                var entry = (ConfigEntryBase)runtimeFields[i].GetValue(null);
                if (!ReferenceEquals(savedConfig[Keys[i]], registered[i]) || !Equals(registered[i].BoxedValue, Before[i]) ||
                    ReferenceEquals(entry, registered[i]) == active || !Equals(entry.BoxedValue, active ? After[i] : Before[i]))
                    return false;
            }
            return true;
        }

        private bool ReadEffective(string value, string digest)
        {
            var snapshot = current.GetValue(inventory);
            if (!Read<bool>(snapshot, "Ready")) return false;
            var row = FindVendorRow(snapshot);
            return row != null && Read<string>(row, "Hash") == VendorHash &&
                Read<string>(row, "Suggestion") == value && Read<string>(row, "Settings") == digest;
        }

        private string OriginalVector() => (string)vector.Invoke(null, new object[] { VendorId, VendorVersion, savedConfig });

        private static object FindVendorRow(object snapshot) => Read<Array>(snapshot, "Entries").Cast<object>()
            .SingleOrDefault(entry => Read<string>(entry, "Id") == VendorId);

        private object Decision(object snapshot, object host)
        {
            var payload = nativeBuild.Invoke(null, new[] { NativePayload, snapshot });
            return nativeCheck.Invoke(null, new[] { payload, host });
        }

        private bool Approved(object snapshot, object host) => Read<bool>(Decision(snapshot, host), "Approved");

        private bool SettingsMismatch(object snapshot, object host)
        {
            var decision = Decision(snapshot, host);
            var issues = Read<Array>(decision, "Issues");
            return !Read<bool>(decision, "Approved") && issues.Length == 1 &&
                Read<string>(issues.GetValue(0), "Id") == VendorId &&
                Read<string>(issues.GetValue(0), "Kind") == "settings";
        }

        private static bool IdleMenu()
        {
            var scene = SceneManager.GetActiveScene();
            if (!scene.IsValid() || scene.name != GameConfig.introSceneName ||
                SceneLoader.IsIntroLoading || (SceneLoader.Instance && SceneLoader.IsLoadingScene))
                return false;
            var net = NetworkManager.Singleton;
            return !net || !(net.IsListening || net.ShutdownInProgress || net.IsHost || net.IsServer || net.IsClient);
        }

        private bool SafePreferences() => bridge && Preference("Steam Friends", "Enabled", false) &&
            Preference("Multiplayer", "SyncSteamInvitations", false) &&
            Preference("Reporting", "AutoReportErrors", false) && Preference("Reporting", "ShareModDiagnostics", false);

        private bool Preference(string section, string key, bool expected) =>
            bridge.Config.TryGetEntry<bool>(section, key, out var entry) && entry.Value == expected;

        private bool SameProcess() => pid > 0 && pid == CurrentProcessId();

        private static int CurrentProcessId()
        {
            using var process = System.Diagnostics.Process.GetCurrentProcess();
            return process.Id;
        }

        private static DiskProof ReadPrivateConfig(string path, ConfigFile save, bool? flippedFlag = null)
        {
            // The explicit vendor save is allowed only in the disposable root.
            // Reject a junction, symlink or hard-linked profile config.
            var file = new FileInfo(path);
            for (var parent = file.Directory; parent != null; parent = parent.Parent)
                if ((parent.Attributes & FileAttributes.ReparsePoint) != 0) return new DiskProof();
            if (!IndependentFile(file)) return new DiskProof();
            save?.Save();
            file.Refresh();
            if (!IndependentFile(file)) return new DiskProof();
            byte[] raw = File.ReadAllBytes(path);
            var read = new ConfigFile(path, false) { SaveOnConfigSet = false };
            bool exact = read.Bind(Keys[0], -1).Value == (int)Before[0] &&
                read.Bind(Keys[1], -1).Value == (int)Before[1] && read.Bind(Keys[2], -1f).Value == (float)Before[2];
            ConfigEntry<bool> flag = null;
            if (flippedFlag.HasValue)
            {
                // A detached ConfigFile points at the already checked directory.
                // Its value never reaches the registered config or a file.
                var detached = new ConfigFile(file.DirectoryName, false) { SaveOnConfigSet = false };
                flag = detached.Bind(DriftKey, flippedFlag.Value);
            }
            return new DiskProof { Safe = true, Personal = exact, Digest = Digest(raw), DetachedFlag = flag };
        }

        private static bool IndependentFile(FileInfo file)
        {
            if (!file.Exists || file.Length <= 0 || file.Length > 64 * 1024 ||
                (file.Attributes & FileAttributes.ReparsePoint) != 0) return false;
            using var stream = new FileStream(file.FullName, FileMode.Open, FileAccess.Read, FileShare.ReadWrite);
            return GetFileInformationByHandle(stream.SafeFileHandle, out var info) && info.NumberOfLinks == 1;
        }

        [StructLayout(LayoutKind.Sequential)]
        private struct FileInformation
        {
            internal uint Attributes, CreationLow, CreationHigh, AccessLow, AccessHigh, WriteLow, WriteHigh;
            internal uint VolumeSerial, SizeHigh, SizeLow, NumberOfLinks, FileIndexHigh, FileIndexLow;
        }

        [DllImport("kernel32.dll", SetLastError = true)]
        [return: MarshalAs(UnmanagedType.Bool)]
        private static extern bool GetFileInformationByHandle(SafeFileHandle file, out FileInformation information);

        private object New(string name, params (string field, object value)[] fields)
        {
            var item = Activator.CreateInstance(Type(name), nonPublic: true);
            foreach (var field in fields) Put(item, field.field, field.value);
            return item;
        }

        private Type Type(string name) => bridgeAssembly.GetType(Namespace + name, throwOnError: true);

        private static MethodInfo Method(Type owner, string name, BindingFlags flags, int parameters) =>
            owner.GetMethods(flags).Single(method => method.Name == name && method.GetParameters().Length == parameters);

        private static void Put(object target, string field, object value) =>
            (target.GetType().GetField(field, Instance) ?? throw new MissingFieldException()).SetValue(target, value);

        private static T Read<T>(object target, string name)
        {
            var type = target.GetType();
            var field = type.GetField(name, Instance);
            if (field != null) return (T)field.GetValue(target);
            return (T)(type.GetProperty(name, Instance) ?? throw new MissingMemberException()).GetValue(target);
        }

        private static string Digest(string value) => Digest(Encoding.UTF8.GetBytes(value));

        private static string Digest(byte[] value)
        {
            using var sha = SHA256.Create();
            return BitConverter.ToString(sha.ComputeHash(value)).Replace("-", "").ToLowerInvariant();
        }

        private void Finish(Result result)
        {
            if (phase == Phase.Done) return;
            var endedAt = phase;
            phase = Phase.Done;
            try { (overlay as IDisposable)?.Dispose(); }
            catch (Exception) { result = Result.Restore; }
            overlay = null;
            Logger.LogInfo($"Invite settings lab status={result} phase={endedAt} verified={verified} baseline={baselineReads} " +
                $"active={activeProofs} effective={effectiveReads} baselineRejected={rejectedBaseline} " +
                $"admitted={admitted} saved={saved} byteStable={byteStable} restored={restored} " +
                $"baselineAccepted={restoredBaseline} restoredHostRejected={rejectedHostAfterRelease} sameProcess={processStable} " +
                $"driftRead={driftRead} driftProofWithdrawn={driftProofWithdrawn} driftAdmissionRejected={driftAdmissionRejected} " +
                $"driftRecovered={driftRecovered} driftDiskStable={driftDiskStable}");
        }

        private void OnDestroy()
        {
            if (armed && phase != Phase.Done) Finish(Result.Unexpected);
        }
    }
}

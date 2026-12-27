using System;
using System.Threading.Tasks;
using BepInEx;
using BepInEx.Bootstrap;
using BepInEx.Configuration;
using BepInEx.Logging;
using Unity.Netcode;
using Request = PlanetCrafterPlayerSync.SteamInviteContext.Request;
using Ticket = PlanetCrafterPlayerSync.SteamInvitePolicy.Ticket;
using static PlanetCrafterPlayerSync.SteamInviteSettingsPolicy;

namespace PlanetCrafterPlayerSync
{
    // Unity owns the offer, entry references and admission state. The
    // preparation worker only reads DLL bytes and builds detached entries.
    internal sealed class SteamInviteSettings : IDisposable
    {
        private const float ClientStartSeconds = 120f;
        private const float StableMenuSeconds = 1f;
        private enum Ownership { Preparing, Ready, Native, Client, World }

        private readonly SessionInventory inventory;
        private readonly ManualLogSource log;
        private SteamInviteSettingsCommand offer;
        private Ticket ticket;
        private SteamInviteSettingsProof terminal;
        private SteamInviteSettingsEntries entries;
        private Task<ConfigEntryBase[]> preparing;
        private object[] desired;
        private NetworkManager manager;
        private Ownership owner;
        private float menuDeadline, nativeDeadline, idleSince = -1f;
        private bool leftMenu, clientDisconnected, worldScopeChanged;
        private string effective, epoch, nativeTicket;
        private int offers, activated, rejected, restored, restoreFailures, readbackInvalidations, readbackRecoveries;

        internal SteamInviteSettings(SessionInventory inventory, ManualLogSource log)
        {
            this.inventory = inventory;
            this.log = log;
        }

        internal bool Engaged => entries != null;
        internal bool Capable => Engaged || terminal != null || inventory.InviteSettingsVerified;

        internal SteamInviteSettingsProof Proof
        {
            get
            {
                if (terminal != null) return Engaged ? null : terminal;
                if (owner == Ownership.Preparing || !ReadbackMatches()) return null;
                if (owner == Ownership.Ready && !inventory.HasInviteSettings(this, effective)) return null;
                return new SteamInviteSettingsProof { nonce = offer.nonce, status = "active", effective = effective };
            }
        }

        internal void Receive(SteamInviteSettingsCommand command, Request request, Ticket pending,
            bool idle, bool share, float now, long utc)
        {
            if (command == null || request?.settingsCapable != true || command.session != request.session)
                return;
            if (command.action == "release" && offer?.SameScope(command) == true)
            {
                if (owner == Ownership.Preparing || owner == Ownership.Ready) End("released", "desktop");
                return;
            }
            if (!ReferenceEquals(request.pending, pending) || pending == null ||
                !MatchesPoll(command, pending, request.session, SteamInviteContext.TargetDigest(pending.connect)))
                return;
            if (offer?.id == command.id)
            {
                if (command.action == "apply" && !offer.SameOffer(command)) Record("ignored", "offer-changed");
                return;
            }
            if (Engaged) return;
            if (command.action == "release")
            {
                offer = command;
                terminal = null;
                End("released", "before-apply");
                return;
            }
            if (command.action != "apply") return;
            offer = command;
            ticket = pending;
            terminal = null;
            owner = Ownership.Preparing;
            if (offers < int.MaxValue) offers++;
            Record("offered", "inventory-stacking");
            if (!idle || request.context?.world != "other" || request.context.phase != "menu" ||
                request.context.share != command.share || share != command.share ||
                !CanApply(command, utc, out var requested) || !inventory.InviteSettingsBaseline(command.before))
            {
                End("failed", "scope");
                return;
            }
            try
            {
                entries = SteamInviteSettingsEntries.Capture(command.before);
                if (entries == null)
                {
                    End("failed", "loaded-settings");
                    return;
                }
                var assembly = entries.Instance.GetType().Assembly;
                var info = Chainloader.PluginInfos[PluginId];
                string path = string.IsNullOrEmpty(assembly.Location) ? info.Location : assembly.Location;
                Guid module = assembly.ManifestModule.ModuleVersionId;
                string name = assembly.GetName().Name;
                string directory = Paths.ConfigPath;
                menuDeadline = now + (float)(command.expires - utc);
                desired = requested;
                preparing = Task.Run(() => SteamInviteSettingsEntries.Prepare(path, module, name, directory, requested));
                inventory.RefreshForInvite();
            }
            catch (Exception error)
            {
                ResearchMode.Failure("invite-settings-prepare", error);
                End("failed", "prepare");
            }
        }

        internal void Tick(Ticket pending, SteamInviteContext.HostContext context, bool idle,
            NetworkManager currentManager, float now, long utc)
        {
            if (!Engaged) return;
            if (terminal != null)
            {
                if (idle) CheckRestoration();
                return;
            }
            if (idle && (owner == Ownership.Native || owner == Ownership.Client) &&
                pending != null && pending.id != offer.id)
            {
                End("released", "fresh-invitation");
                return;
            }
            if (owner == Ownership.Client || owner == Ownership.World)
            {
                ReadbackMatches();
                ObserveClient(context, idle, currentManager, now);
                return;
            }
            if (owner == Ownership.Native)
            {
                ReadbackMatches();
                if (idle && now >= nativeDeadline) End("failed", "client-start-timeout");
                return;
            }
            if (now >= menuDeadline || utc >= offer.expires)
            {
                End("failed", "expired");
                return;
            }
            if (!idle || !ReferenceEquals(ticket, pending) || context?.share != offer.share)
            {
                End("failed", "left-menu");
                return;
            }
            if (owner == Ownership.Ready)
            {
                ReadbackMatches();
                return;
            }
            if (preparing?.IsCompleted != true) return;
            if (preparing.Status != TaskStatus.RanToCompletion || preparing.Result == null)
            {
                _ = preparing.Exception;
                End("failed", "binary-check");
                return;
            }
            if (inventory.VerifiedInviteHashes != null) Activate(preparing.Result);
        }

        private void ObserveClient(SteamInviteContext.HostContext context, bool idle,
            NetworkManager currentManager, float now)
        {
            if (!idle)
            {
                leftMenu = true;
                idleSince = -1f;
            }
            else if (idleSince < 0f)
                idleSince = now;
            if (owner == Ownership.Client && ReferenceEquals(currentManager, manager) &&
                !clientDisconnected && context?.phase == "connected" && context.admitted == offer.id &&
                context.epoch != null)
            {
                owner = Ownership.World;
                epoch = context.epoch;
                worldScopeChanged = false;
                Record("world-bound", "admitted");
            }
            else if (idle && (clientDisconnected ||
                now - idleSince >= StableMenuSeconds && (owner == Ownership.World || leftMenu || now >= nativeDeadline)))
                End("released", "menu");
            else if (owner == Ownership.World && context?.phase == "connected" &&
                (!ReferenceEquals(currentManager, manager) || context.epoch != epoch || context.admitted != offer.id) &&
                !worldScopeChanged)
            {
                worldScopeChanged = true;
                Record("world-scope-changed", "await-menu");
            }
        }

        private void Activate(ConfigEntryBase[] detached)
        {
            try
            {
                if (!entries.CurrentOwner() || entries.OriginalVector() != offer.before || !entries.Swap(detached))
                {
                    End("failed", "baseline-changed");
                    return;
                }
                string readback = entries.EffectiveVector();
                if (readback == null || readback != offer.after)
                {
                    End("failed", "readback");
                    return;
                }
                effective = Digest(readback);
                if (!inventory.SetInviteSettings(this, offer.before, readback, effective, ReadbackMatches))
                {
                    End("failed", "inventory");
                    return;
                }
                preparing = null;
                owner = Ownership.Ready;
                if (activated < int.MaxValue) activated++;
                Record("active", "inventory-stacking");
            }
            catch (Exception error)
            {
                ResearchMode.Failure("invite-settings-apply", error);
                End("failed", "swap");
            }
        }

        private bool ReadbackMatches()
        {
            if (entries == null || effective == null) return false;
            bool matches = false;
            string reason = "effective-values";
            try { matches = entries.EffectiveMatches(desired); }
            catch (Exception) { reason = "readback-failed"; }
            switch (inventory.ObserveInviteSettings(this, matches))
            {
                case SteamInviteSettingsReadback.Invalidated:
                    if (readbackInvalidations < int.MaxValue) readbackInvalidations++;
                    Record("readback-invalidated", reason);
                    break;
                case SteamInviteSettingsReadback.Recovered:
                    if (readbackRecoveries < int.MaxValue) readbackRecoveries++;
                    Record("readback-recovered", reason);
                    break;
            }
            return matches;
        }

        internal bool CanResume(SteamInvitePolicy.Decision decision, Request request, Ticket pending, long utc)
        {
            if (decision.settingsNonce == null) return !Engaged && offer?.id != decision.id;
            return owner == Ownership.Ready && terminal == null && offer != null && utc < offer.expires &&
                ReferenceEquals(pending, ticket) && ReferenceEquals(request.pending, ticket) &&
                decision.id == offer.id && decision.peer == offer.peer && decision.settingsNonce == offer.nonce &&
                request.settings?.status == "active" && request.settings.nonce == offer.nonce &&
                request.settings.effective == effective && ReadbackMatches() &&
                entries.OriginalVector() == offer.before && inventory.HasInviteSettings(this, effective);
        }

        // Native consumption and StartClient can occur on separate frames.
        // Remember the expected ticket even if its temporary settings expire.
        internal bool BeginNative(string id, string nonce, float now, long utc)
        {
            if (nonce == null) return !Engaged && offer?.id != id;
            if (owner != Ownership.Ready || terminal != null || offer == null || offer.id != id ||
                nonce != offer.nonce || utc >= offer.expires || now >= menuDeadline ||
                inventory.ShareManifest != offer.share || !ReadbackMatches() ||
                !inventory.HasInviteSettings(this, effective)) return false;
            owner = Ownership.Native;
            nativeTicket = id;
            nativeDeadline = now + ClientStartSeconds;
            return true;
        }

        internal bool BeginClient(string id, NetworkManager currentManager, float now)
        {
            if (!Engaged) return id != nativeTicket;
            if (owner != Ownership.Native || terminal != null || nativeTicket != id || !currentManager ||
                now >= nativeDeadline || inventory.ShareManifest != offer.share ||
                !ReadbackMatches() || !inventory.HasInviteSettings(this, effective))
            {
                // A different ticket cannot cut short an admitted world.
                if (owner != Ownership.Client && owner != Ownership.World)
                    End("failed", "client-start");
                return false;
            }
            owner = Ownership.Client;
            manager = currentManager;
            leftMenu = false;
            clientDisconnected = false;
            idleSince = -1f;
            return true;
        }

        internal void ClientDisconnected(NetworkManager currentManager)
        {
            if (!Engaged || !ReferenceEquals(currentManager, manager) ||
                (owner != Ownership.Client && owner != Ownership.World) || clientDisconnected) return;
            clientDisconnected = true;
            Record("client-disconnected", "await-menu");
        }

        internal void Cancel(string id)
        {
            if (Engaged && offer.id == id && owner != Ownership.Client && owner != Ownership.World)
                End("released", "cancelled");
        }

        internal void IndependentStart()
        {
            if (Engaged) End("released", "independent-start");
        }

        private void End(string status, string tag)
        {
            inventory.ClearInviteSettings(this);
            if (terminal != null)
            {
                CheckRestoration();
                return;
            }
            if (preparing != null)
            {
                // Observe exceptions even after abandoning the worker.
                _ = preparing.ContinueWith(done => _ = done.Exception, TaskScheduler.Default);
                preparing = null;
            }
            terminal = new SteamInviteSettingsProof { nonce = offer.nonce, status = status };
            if (status == "failed" && rejected < int.MaxValue) rejected++;
            bool wasActive = effective != null;
            effective = null;
            desired = null;
            if (CheckRestoration() && wasActive && restored < int.MaxValue) restored++;
            manager = null;
            epoch = null;
            ticket = null;
            Record(status, tag);
        }

        private bool CheckRestoration()
        {
            if (entries?.Restore() == false)
            {
                if (restoreFailures < int.MaxValue) restoreFailures++;
                if (restoreFailures == 1) Record("restore-incomplete", "field-unavailable");
                return false;
            }
            entries = null;
            return true;
        }

        private void Record(string action, string tag)
        {
            ResearchMode.Record("invite-settings", action, a: offers, b: activated, c: rejected, tag: tag);
            log.LogInfo($"Steam session settings {action}. offered={offers} active={activated} rejected={rejected} restored={restored} restore_failures={restoreFailures} readback_invalidated={readbackInvalidations} readback_recovered={readbackRecoveries}");
        }

        public void Dispose()
        {
            if (Engaged) End("released", "teardown");
        }
    }
}

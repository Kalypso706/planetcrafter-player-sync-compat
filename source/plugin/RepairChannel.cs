using System;
using System.Diagnostics;
using System.IO;
using System.Text;
using System.Threading;
using System.Threading.Tasks;
using BepInEx.Logging;

namespace PlanetCrafterPlayerSync
{
    internal sealed partial class RepairChannel : IDisposable
    {
        private const int MaxReceiptBytes = 128 * 1024;
        private const int PollBytes = 4096;
        private const int PollMilliseconds = 1400;
        private static readonly long PollDelay = Stopwatch.Frequency * 3L / 2;
        private static readonly long LeaseAge = Stopwatch.Frequency * 6L;
        private static readonly long WriteDelay = Stopwatch.Frequency;
        private static readonly long Heartbeat = Stopwatch.Frequency * 6L;
        private static readonly SemaphoreSlim WriterGate = new SemaphoreSlim(1);
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);

        internal delegate string Transport(string path, string payload, string csrf, CancellationToken token);

        private readonly string root, session;
        private readonly ManualLogSource log;
        private readonly Transport exchange;
        private readonly CancellationTokenSource stop = new CancellationTokenSource();

        private Receipt current, writtenSnapshot;
        private Build[] hashedKit;
        private string kitSha256, csrf;
        private ActiveScope scope;
        private Command pending;
        private Command abandonedApproval;
        private ActionChoice choice;
        private PollFlight flight;
        private Task writing;
        private long nextPoll, lastPoll, intentDeadline, nextWrite, nextHeartbeat;
        private long pollSequence, receiptSequence, polls, pollFailures, saved, writeFailures, scopeDrops, coalesced;
        private long staged, approved, rejected, applied, blocked;
        private long authorizationEpoch, authorizationPauses, staleAuthorizations;
        private bool authorizationReady = true;
        private bool writeBacklog, stopped;

        internal RepairChannel(string root, string bindingSession, ManualLogSource log, Transport exchange = null)
        {
            this.root = root;
            session = bindingSession;
            this.log = log;
            this.exchange = exchange ?? DefaultExchange;
        }

        // All public instance calls occur on the Unity thread. Pending exposes
        // the object identity F7 must return when the player clicks its button.
        internal Command Pending
        {
            get
            {
                long now = Stopwatch.GetTimestamp();
                return !stopped && authorizationReady && Fresh(now) && now < intentDeadline &&
                    !Abandoned(pending) && CanRunCommand(pending, current, UtcNow())
                    ? pending : null;
            }
        }

        internal bool TryApprove(Command command, Func<Command, string> apply)
        {
            if (apply == null || command == null || !ReferenceEquals(command, Pending))
                return false;
            choice = new ActionChoice(command, "approve", apply: apply);
            pending = null;
            nextPoll = 0;
            approved++;
            // Tick can run the delegate only after the same bridge redeems the
            // current intent with the desktop. F7 never runs a network wait.
            return true;
        }

        internal bool TryReject(Command command)
        {
            if (command == null || !ReferenceEquals(command, Pending))
                return false;
            choice = new ActionChoice(command, "reject");
            pending = null;
            nextPoll = 0;
            rejected++;
            return true;
        }

        internal void Tick(Receipt snapshot, bool authorize = true, bool resetAuthorization = false)
        {
            if (stopped)
                return;
            long now = Stopwatch.GetTimestamp(), utc = UtcNow();
            current = snapshot;
            ObserveScope(snapshot);
            if (resetAuthorization) SetAuthorization(false);
            SetAuthorization(authorize);
            MaintainRecipe(now, utc);
            MaintainModules(now, utc);
            if (!Fresh(now) || now >= intentDeadline)
                DropIntent();
            CompleteWrite();
            StartWrite(snapshot, now, utc);
            CompletePoll(now, utc);
            CompleteModuleLoad(now, utc);
            if (scope != null && flight == null && now >= nextPoll)
                StartPoll(now);
        }

        private bool Fresh(long now) => lastPoll != 0 && now - lastPoll < LeaseAge;

        private static long UtcNow() => DateTimeOffset.UtcNow.ToUnixTimeSeconds();

        private void SetAuthorization(bool authorize)
        {
            if (authorizationReady == authorize) return;
            authorizationReady = authorize;
            if (authorize)
            {
                nextPoll = 0;
                return;
            }

            // Keep the established bridge nonce and poll sequence intact. An
            // approval handed to the desktop may already have minted a grant.
            // That ID must never be accepted across this authorization gap.
            authorizationEpoch++;
            authorizationPauses++;
            WithdrawCurrentRecipe("authorization changed");
            WithdrawModuleScope(Stopwatch.GetTimestamp(), "authorization changed");
            if (pending != null)
            {
                pending = null;
                scopeDrops++;
            }
            if (choice?.Intent == "approve")
            {
                abandonedApproval = choice.Command;
                choice = null;
                scopeDrops++;
            }
            if (choice == null) intentDeadline = 0;
            nextPoll = 0;
        }

        private bool Abandoned(Command command) =>
            command != null && abandonedApproval != null && command.id == abandonedApproval.id;

        private void ObserveScope(Receipt receipt)
        {
            if (!ReadyReceipt(receipt) || !Hex(session, 32))
            {
                ClearScope();
                return;
            }
            if (!ReferenceEquals(receipt.kit, hashedKit))
            {
                hashedKit = receipt.kit;
                kitSha256 = KitSha256(hashedKit);
            }
            if (kitSha256 == null)
            {
                ClearScope();
                return;
            }
            if (scope != null && scope.Same(receipt, kitSha256))
                return;
            ClearScope();
            scope = new ActiveScope(session, receipt, kitSha256);
        }

        private void DropIntent()
        {
            if (pending != null || choice != null)
                scopeDrops++;
            pending = null;
            choice = null;
            intentDeadline = 0;
        }

        private void ClearScope()
        {
            WithdrawModuleScope(Stopwatch.GetTimestamp(), "scope changed");
            DropIntent();
            WithdrawCurrentRecipe("scope changed");
            scope = null;
            abandonedApproval = null;
            lastPoll = 0;
            nextPoll = 0;
            pollSequence = 0;
            csrf = null;
            recipeVersion = 0;
            moduleVersion = 0;
        }

        private void StartPoll(long now)
        {
            var form = scope.Form(++pollSequence, choice);
            var request = new PollFlight(scope, choice, now, authorizationEpoch, authorizationReady);
            var token = stop.Token;
            var credential = csrf;
            bool recipeReady = withdrawRecipe != null;
            int negotiated = recipeVersion, revision = CurrentRecipeRevision;
            string digest = activeRecipeDigest;
            bool modulesReady = prepareModule != null;
            int negotiatedModules = moduleVersion;
            var modules = modulesReady ? ActiveModuleRevisions() : null;
            var previous = choice?.Command ?? pending;
            request.Worker = Task.Run(() => Poll(form, credential, recipeReady, negotiated, revision, digest,
                modulesReady, negotiatedModules, modules, previous, token), token);
            flight = request;
            nextPoll = now + PollDelay;
        }

        private async Task<PollResult> Poll(PollForm form, string credential, bool recipeReady, int negotiated,
            int revision, string digest, bool modulesReady, int negotiatedModules, ModuleRevision[] modules,
            Command previous, CancellationToken token)
        {
            try
            {
                if (credential == null)
                {
                    var binding = SteamFriendProtocol.Decode<SessionReply>(exchange(SessionPath, null, null, token));
                    if (binding?.schema != Schema || binding.session != form.session || !Hex(binding.csrf, 64))
                        return null;
                    credential = binding.csrf;
                    negotiated = recipeReady && binding.recipeVersion == RecipeProtocolVersion ? RecipeProtocolVersion : 0;
                    negotiatedModules = modulesReady && binding.moduleVersion == ModuleProtocolVersion ? ModuleProtocolVersion : 0;
                }
                if (negotiated == RecipeProtocolVersion)
                {
                    form.recipeVersion = negotiated;
                    form.activeRecipeRevision = revision;
                    form.activeRecipeDigest = digest;
                }
                if (negotiatedModules == ModuleProtocolVersion)
                {
                    form.moduleVersion = negotiatedModules;
                    form.activeModules = modules;
                }
                string json = SteamFriendProtocol.Encode(form);
                string response = exchange(PollPath, json, credential, token);
                if (response == null || response.Length > (negotiatedModules == ModuleProtocolVersion ? ModulePollBytes : PollBytes))
                    return null;
                var reply = SteamFriendProtocol.Decode<PollReply>(response);
                if (!form.Same(reply)) return null;
                if (!ValidModuleRevocations(reply.revokeModules) ||
                    (negotiatedModules != ModuleProtocolVersion && reply.revokeModules?.Length > 0))
                    return null;
                var command = reply.command;
                if (negotiated == RecipeProtocolVersion && IsRecipe(command) && command.recipe != null)
                    command.recipeVerified = command.recipe.Valid(UtcNow()) &&
                        command.recipeDigest == RecipeDigest(command.recipe);
                if (negotiatedModules == ModuleProtocolVersion && command != null)
                    await PrepareModuleOffer(command, previous, form.intent == "approve", token).ConfigureAwait(false);
                return new PollResult(credential, reply, negotiated, negotiatedModules);
            }
            catch (Exception)
            {
                // This optional channel never emits a raw local URL, token or
                // exception message in diagnostics.
                return null;
            }
        }

        private static string DefaultExchange(string path, string payload, string csrf, CancellationToken token) =>
            ErrorDelivery.Exchange(path, payload, csrf, PollMilliseconds, path == PollPath ? ModulePollBytes : PollBytes, token);

        private void CompletePoll(long now, long utc)
        {
            var request = flight;
            if (request == null || !request.Worker.IsCompleted)
                return;
            flight = null;
            PollResult result = null;
            if (request.Worker.Status == TaskStatus.RanToCompletion)
                result = request.Worker.GetAwaiter().GetResult();
            else if (request.Worker.IsFaulted)
                _ = request.Worker.Exception;
            if (!ReferenceEquals(request.Scope, scope) || now - request.Started > LeaseAge)
            {
                scopeDrops++;
                return;
            }
            if (result == null)
            {
                csrf = null;
                pollFailures++;
                if (pollFailures == 3 || pollFailures % 128 == 0)
                    log.LogInfo("Live repair channel awaiting verification. " + Counts());
                return;
            }
            lastPoll = now;
            csrf = result.Csrf;
            polls++;
            ObserveRecipeProtocol(result);
            ObserveModuleProtocol(result, now);
            if (!authorizationReady || !request.Authorized || request.AuthorizationEpoch != authorizationEpoch)
            {
                AcceptSuspendedReply(request, result.Reply, now, utc);
                return;
            }
            AcceptReply(request, result.Reply, now, utc);
        }

        private void AcceptSuspendedReply(PollFlight request, PollReply reply, long now, long utc)
        {
            // A terminal acknowledgement can cross this pause. A request or
            // grant fetched in either older authority or no authority cannot.
            var submitted = request.Choice;
            if (submitted != null && submitted.Intent != "approve" && ReferenceEquals(submitted, choice) &&
                reply.observedId == submitted.Command.id && reply.observedIntent == submitted.Intent)
                choice = null;
            if (reply.command != null || !string.IsNullOrEmpty(reply.grantId))
                staleAuthorizations++;
            if (choice == null && submitted?.Intent == "approve" && Abandoned(submitted.Command) &&
                ValidGrant(reply, submitted.Command, utc))
            {
                // The desktop consumed the approval while Unity had already
                // suspended it. Send a terminal denial without running it.
                blocked++;
                choice = new ActionChoice(submitted.Command, "result", "blocked");
                intentDeadline = now + LeaseAge;
                nextPoll = 0;
            }
        }

        private void AcceptReply(PollFlight request, PollReply reply, long now, long utc)
        {
            if (ModuleLoading)
                return;
            if (choice != null)
            {
                if (ReferenceEquals(request.Choice, choice))
                {
                    if (choice.Intent == "approve" && !Abandoned(choice.Command) &&
                        CanRunCommand(choice.Command, current, utc) &&
                        ValidGrant(reply, choice.Command, utc))
                    {
                        Commit(now, reply);
                        return;
                    }
                    if (reply.observedId == choice.Command.id && reply.observedIntent == choice.Intent)
                    {
                        choice = null;
                    }
                    else if (!choice.Command.Same(reply.command))
                    {
                        DropIntent();
                    }
                }
                if (choice != null)
                    return;
            }
            if (reply.command == null)
            {
                DropIntent();
                return;
            }
            if (Abandoned(reply.command) || !CanRunCommand(reply.command, current, utc))
            {
                RejectModuleOffer(reply.command);
                if (pending != null)
                    DropIntent();
                scopeDrops++;
                return;
            }
            if (pending == null || !pending.Same(reply.command))
            {
                DropIntent();
                pending = reply.command;
                intentDeadline = now + (pending.expiresAt - utc) * Stopwatch.Frequency;
                staged++;
                if (pending.preparedModule != null) modulesPrepared++;
            }
        }

        private void Commit(long now, PollReply reply)
        {
            var completed = choice;
            choice = null;
            string outcome;
            try
            {
                moduleGrantUntil = reply.grantUntil;
                if (IsModule(completed.Command) && completed.Command.operation == "activate")
                    completed.Command.preparedModule = reply.command.preparedModule;
                outcome = completed.Apply(completed.Command);
                if (outcome == "module-loading" && IsModule(completed.Command) && ModuleLoading)
                    return;
            }
            catch (Exception)
            {
                outcome = "blocked";
            }
            finally { moduleGrantUntil = 0; }
            outcome = outcome == "applied" ? "applied" : "blocked";
            if (outcome == "applied") applied++;
            else blocked++;
            choice = new ActionChoice(completed.Command, "result", outcome);
            nextPoll = 0;
            intentDeadline = now + LeaseAge;
        }

        private void CompleteWrite()
        {
            if (writing == null || !writing.IsCompleted)
                return;
            if (writing.IsFaulted)
            {
                _ = writing.Exception;
                writeFailures++;
                if (writeFailures == 1 || writeFailures % 32 == 0)
                    log.LogWarning("Live repair receipt could not be written. " + Counts());
            }
            else if (!writing.IsCanceled)
            {
                saved++;
                if (saved == 1 || saved % 64 == 0)
                    log.LogInfo("Live repair receipt saved. " + Counts());
            }
            writing = null;
        }

        private void StartWrite(Receipt snapshot, long now, long utc)
        {
            if (snapshot == null || now < nextWrite ||
                (ReferenceEquals(snapshot, writtenSnapshot) && now < nextHeartbeat))
                return;
            if (writing != null)
            {
                if (!writeBacklog)
                    coalesced++;
                writeBacklog = true;
                return;
            }

            writeBacklog = false;
            nextWrite = now + WriteDelay;
            nextHeartbeat = now + Heartbeat;
            writtenSnapshot = snapshot;
            var copy = Freeze(snapshot, session, ++receiptSequence, utc);
            if (copy == null)
            {
                scopeDrops++;
                return;
            }
            var token = stop.Token;
            writing = Task.Run(() => WriteReceipt(root, copy, token), token);
        }

        private static void WriteReceipt(string root, Receipt snapshot, CancellationToken token)
        {
            byte[] payload = Utf8.GetBytes(SteamFriendProtocol.Encode(snapshot));
            if (payload.Length > MaxReceiptBytes)
                throw new IOException("Live repair receipt exceeds its size limit.");
            WriterGate.Wait(token);
            string basePath = null, directory = null, temporary = null;
            bool created = false;
            try
            {
                basePath = Path.GetFullPath(root);
                if (basePath.Length > Path.GetPathRoot(basePath).Length)
                    basePath = basePath.TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar);
                BindingPublisher.ValidateDirectory(basePath);
                directory = Path.Combine(basePath, "PlayerSync");
                Directory.CreateDirectory(directory);
                BindingPublisher.ValidateDirectory(directory);
                string target = Path.Combine(directory, "live-repairs.json");
                BindingPublisher.ValidateTarget(target);
                temporary = Path.Combine(directory, "live-repairs-" + Guid.NewGuid().ToString("N") + ".tmp");
                using (var stream = new FileStream(temporary, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                {
                    created = true;
                    stream.Write(payload, 0, payload.Length);
                    stream.Flush(true);
                }
                BindingPublisher.ValidateDirectory(basePath);
                BindingPublisher.ValidateDirectory(directory);
                BindingPublisher.ValidateTarget(target);
                token.ThrowIfCancellationRequested();
                BindingPublisher.RenameSnapshot(temporary, target);
                created = false;
            }
            finally
            {
                try
                {
                    if (created)
                    {
                        BindingPublisher.ValidateDirectory(basePath);
                        BindingPublisher.ValidateDirectory(directory);
                        File.Delete(temporary);
                    }
                }
                finally
                {
                    WriterGate.Release();
                }
            }
        }

        private string Counts() =>
            $"polls={polls} pollFailures={pollFailures} staged={staged} approvals={approved} rejections={rejected} " +
            $"applied={applied} blocked={blocked} discarded={scopeDrops} receipts={saved} " +
            $"receiptFailures={writeFailures} receiptBacklog={coalesced} " +
            $"authorizationPauses={authorizationPauses} staleAuthorizations={staleAuthorizations} " + RecipeCounts() + " " + ModuleCounts();

        public void Dispose()
        {
            if (stopped)
                return;
            stopped = true;
            stop.Cancel();
            ClearScope();
            current = writtenSnapshot = null;
            hashedKit = null;
            var workerA = flight?.Worker ?? Task.CompletedTask;
            var workerB = writing ?? Task.CompletedTask;
            Task.WhenAll(workerA, workerB).ContinueWith(completed =>
            {
                if (completed.IsFaulted) _ = completed.Exception;
                stop.Dispose();
            }, TaskScheduler.Default);
            log.LogInfo("Live repair channel stopped. " + Counts());
        }

        private sealed class PollFlight
        {
            internal readonly ActiveScope Scope;
            internal readonly ActionChoice Choice;
            internal readonly long Started, AuthorizationEpoch;
            internal readonly bool Authorized;
            internal Task<PollResult> Worker;

            internal PollFlight(ActiveScope scope, ActionChoice choice, long started, long authorizationEpoch, bool authorized)
            {
                Scope = scope;
                Choice = choice;
                Started = started;
                AuthorizationEpoch = authorizationEpoch;
                Authorized = authorized;
            }
        }

        private sealed class PollResult
        {
            internal readonly string Csrf;
            internal readonly PollReply Reply;
            internal readonly int RecipeVersion;
            internal readonly int ModuleVersion;

            internal PollResult(string csrf, PollReply reply, int recipeVersion, int moduleVersion)
            {
                Csrf = csrf;
                Reply = reply;
                RecipeVersion = recipeVersion;
                ModuleVersion = moduleVersion;
            }
        }
    }
}

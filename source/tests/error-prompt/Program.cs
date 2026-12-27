using System;
using System.Threading;
using System.Threading.Tasks;
using PlanetCrafterPlayerSync;

int passed = 0;
void Check(bool expected, string name)
{
    if (!expected)
        throw new InvalidOperationException(name);
    passed++;
    Console.WriteLine("PASS " + name);
}

var buffer = new ErrorCaptureBuffer<int>(2);
Check(buffer.TryEnqueue(1), "Capture accepts its first entry");
Check(buffer.TryEnqueue(2), "Capture accepts up to capacity");
Check(!buffer.TryEnqueue(3), "Capture drops new entries above capacity");
Check(buffer.TryDequeue(out int item, out int occurrences) && item == 1 && occurrences == 1,
    "Capture preserves insertion order");
Check(buffer.TryEnqueue(4), "Reading an entry releases capacity");
Check(buffer.TryDequeue(out item, out _) && item == 2 && buffer.TryDequeue(out item, out _) && item == 4 &&
    !buffer.TryDequeue(out _, out _), "Dropped entry does not enter the queue");

var concurrent = new ErrorCaptureBuffer<int>(16);
int admitted = 0;
Parallel.For(0, 512, index =>
{
    if (concurrent.TryEnqueue(index))
        Interlocked.Increment(ref admitted);
});
Check(admitted == 16, "Concurrent producers honor the capture bound");
int drained = 0;
while (concurrent.TryDequeue(out _, out int admittedCount)) drained += admittedCount;
Check(drained == 16, "Every admitted concurrent entry can be drained");

var burst = new ErrorCaptureBuffer<RawError>(128);
const string source = "Unity Log";
var network = new RawError(source, LifecycleErrorObservation.InactiveNetworkContainer, 1, null, true);
var tree = new RawError(source, LifecycleErrorObservation.InactiveTree, 1, null, true);
var collider = new RawError(source, LifecycleErrorObservation.ConcaveCollider + "\nScene hierarchy path", 1, null, true);
bool burstAccepted = true;
for (int i = 0; i < 28; i++)
    burstAccepted &= burst.TryEnqueue(network) & burst.TryEnqueue(tree);
burstAccepted &= burst.TryEnqueue(collider);
Check(burstAccepted && burst.HighWater == 3 && burst.Merged == 54, "The 57-error lifecycle burst needs three slots");
Check(burst.TryDequeue(out var error, out occurrences) && error.Equals(network) && occurrences == 28 &&
      burst.TryDequeue(out error, out occurrences) && error.Equals(tree) && occurrences == 28 &&
      burst.TryDequeue(out error, out occurrences) && error.Equals(collider) && occurrences == 1,
      "The lifecycle burst keeps its original order and all occurrences");
Check(LifecycleErrorObservation.Classify(source, network.Text) == LifecycleError.InactiveNetworkContainer &&
      LifecycleErrorObservation.Classify(source, tree.Text) == LifecycleError.InactiveTree &&
      LifecycleErrorObservation.Classify(source, collider.Text) == LifecycleError.ConcaveCollider &&
      LifecycleErrorObservation.Classify("Other mod", tree.Text) == LifecycleError.None &&
      LifecycleErrorObservation.Classify(source, tree.Text + " with extra text") == LifecycleError.None,
      "Local counters recognize the exact Unity message lines");

var isolated = new ErrorCaptureBuffer<RawError>(8);
object consentA = new string('x', 1), consentB = new string('x', 1);
const string withStack = "Error\nGame.A()";
var key = new RawError(source, withStack, 1, consentA, true);
Check(isolated.TryEnqueue(key) && isolated.TryEnqueue(new RawError(source, withStack, 1, consentA, true)) &&
      isolated.TryEnqueue(new RawError(source, withStack, 1, consentB, true)) &&
      isolated.TryEnqueue(new RawError(source, withStack, 3, consentA, true)) &&
      isolated.TryEnqueue(new RawError(source, "Error\nGame.B()", 1, consentA, true)) &&
      isolated.TryEnqueue(new RawError("Different source", withStack, 1, consentA, true)) &&
      isolated.TryEnqueue(new RawError(source, withStack, 1, consentA, false)) &&
      isolated.TryEnqueue(new RawError(source, withStack, 1, consentA, false)) &&
      isolated.HighWater == 7 && isolated.Merged == 1,
      "Capture keys preserve source, stack, generation, consent identity and incomplete records");
Check(isolated.TryDequeue(out error, out occurrences) && error.Equals(key) && occurrences == 2 &&
      isolated.TryDequeue(out error, out occurrences) && ReferenceEquals(error.Consent, consentB) && occurrences == 1 &&
      isolated.DiscardPending() == 5 && !isolated.TryDequeue(out _, out _),
      "Discarding a capture counts its occurrences and empties the buffer");

var full = new ErrorCaptureBuffer<int>(128);
bool capacityAccepted = true;
for (int i = 0; i < 128; i++) capacityAccepted &= full.TryEnqueue(i);
Check(capacityAccepted && full.HighWater == 128 && !full.TryEnqueue(128) && full.TryEnqueue(0) &&
      full.TryDequeue(out item, out occurrences) && item == 0 && occurrences == 2,
      "A full distinct buffer accepts repeats of its pending keys");

var racing = new ErrorCaptureBuffer<int>(8);
int producersDone = 0;
var consuming = Task.Run(() =>
{
    long total = 0;
    while (Volatile.Read(ref producersDone) == 0)
    {
        if (racing.TryDequeue(out _, out int count)) total += count;
        else Thread.Yield();
    }
    while (racing.TryDequeue(out _, out int remaining)) total += remaining;
    return total;
});
int acceptedRepeats = 0;
Parallel.For(0, 10000, i =>
{
    if (racing.TryEnqueue(i % 4)) Interlocked.Increment(ref acceptedRepeats);
});
Volatile.Write(ref producersDone, 1);
Check(acceptedRepeats == 10000 && consuming.GetAwaiter().GetResult() == acceptedRepeats,
      "Concurrent producers and a draining consumer conserve all accepted occurrences");

var policy = new ErrorPromptPolicy<string>();
policy.Record("Mod", "Error", "preview", 0, 1);
policy.Record("Mod", "Error", "same redacted preview", 1, 3);
policy.PickNext(2, false);
Check(policy.Current == null, "Busy UI defers a prompt");
policy.PickNext(3, true);
Check(policy.Current.Count == 4 && policy.Current.Preview == "preview" && policy.Coalesced == 3,
    "Redacted repeats coalesce and keep the original preview");
Check(double.IsNaN(policy.Current.TimeShown) && !policy.Expired(7.99), "Display clock waits for rendering");
policy.MarkVisible(8);
policy.MarkVisible(9);
policy.Record("Mod", "Error", "preview", 10, 2);
Check(policy.Current.TimeShown == 8 && policy.Current.Count == 6 && !policy.Expired(12.999),
    "Repaints and repeats do not reset the displayed deadline");
Check(policy.Expired(13), "Visible prompt expires after five seconds");
Check(policy.Complete(13).Preview == "preview" && policy.Current == null, "Completion returns the exact displayed preview");

policy.Record("Mod", "Error", "preview", 13, 1);
policy.Record("Another mod", "Error", "different source", 13, 1);
policy.PickNext(14.999, true);
Check(policy.RepeatSuppressed == 1 && policy.Current == null, "A shown family stays quiet and prompt spacing applies");
policy.PickNext(15, true);
Check(policy.Current.Count == 1 && policy.Current.Preview == "different source", "The same text from another source stays distinct");
policy.Complete(15);
policy.Record("Mod", "Error", "new preview", 58, 1);
policy.PickNext(58, true);
Check(policy.Current == null, "The same family stays quiet after 45 seconds");
var quiet = policy.PickQuiet(58, null);
Check(quiet.Count == 2 && quiet.Preview == "preview" && quiet.Consent == null,
    "Repeat delivery preserves the preview and counts a batch without an alert");
policy.CompleteQuiet(true);
policy.Record("mod", "  ERROR  ", "case and whitespace variant", 62, 1);
policy.PickNext(62, true);
Check(policy.Current == null && policy.RepeatSuppressed == 3, "Case and whitespace variants share a popup");
Check(policy.PickQuiet(62, null) == null, "Quiet deliveries leave room for first alerts and manual reports");
policy.Record("Mod", "Error", "preview", 104, 2);
Check(policy.PickQuiet(104, null).Preview == "case and whitespace variant" && policy.RepeatDraftCovered == 2,
    "Repeated local copies are covered by the first quiet draft");

var busy = new ErrorPromptPolicy<string>();
busy.Record("Mod", "Error", "draft", 0, 1);
busy.PickNext(44.999, false);
Check(busy.Current == null, "Busy prompt waits its full queue deadline");
busy.PickNext(45, false);
Check(busy.Expired(45) && busy.Complete(45).Preview == "draft", "A busy queue releases an expired entry for a local draft");
busy.Record("Mod", "Error", "later", 100, 1);
busy.PickNext(100, true);
Check(busy.Current.Preview == "later", "An unseen completion does not suppress a future first alert");

var storm = new ErrorPromptPolicy<int>();
for (int i = 0; i < 40; i++)
    storm.Record("Mod", "Error " + i, i, 0, 1);
Check(storm.Dropped == 32, "Distinct errors have a bounded pending queue");
storm.PickNext(0, true);
Check(storm.Current.Preview == 0, "A storm preserves the first queued error");
Check(storm.Clear() == 8 && storm.Current == null, "Disabling capture discards pending and active prompts");

var optIn = new object();
var reporting = new ErrorPromptPolicy<string>();
reporting.Record("Mod", "Before", "preview", 0, 1);
reporting.Record("Mod", "Before", "preview", 1, 1, optIn);
reporting.PickNext(1, true);
reporting.MarkVisible(1);
Check(!reporting.Current.CanAutoReport(null), "Default timeout keeps drafts local");
Check(!reporting.Current.CanAutoReport(optIn), "Opt-in and coalescing cannot promote an older error");
reporting.Complete(6);
reporting.Record("Mod", "New", "preview", 8, 1, optIn);
reporting.PickNext(8, true);
Check(!reporting.Current.CanAutoReport(optIn), "Unseen errors cannot auto-report");
reporting.MarkVisible(8);
Check(!reporting.Expired(12.99) && reporting.Expired(13) && reporting.Current.CanAutoReport(optIn),
    "A visible opted-in error qualifies at the five-second timeout");
Check(!reporting.Current.CanAutoReport(null), "Disabling auto-report revokes pending consent");
Check(!reporting.Current.CanAutoReport(new object()), "Re-enabling cannot restore old consent");
reporting.Current.Consent = null;
Check(!reporting.Current.CanAutoReport(optIn), "A hidden prompt stays local when focus returns");
reporting.Complete(13);
reporting.Record("Mod", "New", "preview", 15, 5, optIn);
Check(reporting.PickQuiet(60, optIn).Consent == null, "An interrupted first alert leaves repeats local");

var sent = new ErrorPromptPolicy<string>();
sent.Record("Mod", "Redacted error", "same preview", 0, 1, optIn);
sent.PickNext(0, true);
sent.MarkVisible(0);
sent.Complete(5, optIn);
sent.Record("Mod", "Redacted error", "same preview", 10, 400, optIn);
sent.Record("Mod", "Redacted error", "same preview", 11, 300, optIn);
quiet = sent.PickQuiet(11, optIn);
Check(quiet.Count == 700 && quiet.Consent == optIn && sent.RepeatCoalesced == 699,
    "An opted-in storm sends one quiet batch with every occurrence counted");
sent.Record("Mod", "Redacted error", "same preview", 12, 2, optIn);
Check(sent.PickQuiet(14, optIn) == null, "Quiet delivery has only one in-flight batch");
sent.CompleteQuiet(false);
Check(sent.PickQuiet(55.99, optIn) == null && sent.PickQuiet(56, new object()).Consent == null,
    "Re-enabling automatic reporting does not carry consent forward");
sent.CompleteQuiet(true);
Check(sent.Clear() == 0, "Disabling discards no completed reports");
sent.Record("Mod", "Redacted error", "same preview", 150, 1, optIn);
sent.PickNext(150, true);
Check(sent.Current == null && sent.PickQuiet(195, optIn).Consent == null,
    "Popup toggles preserve the seen family and revoke earlier repeat consent");
var newLaunch = new ErrorPromptPolicy<string>();
newLaunch.Record("Mod", "Redacted error", "same preview", 0, 1);
newLaunch.PickNext(0, true);
Check(newLaunch.Current != null, "A fresh game launch can show a first alert for the same error");

var background = new ErrorPromptPolicy<string>();
background.Record("Mod", "Private background error", "preview", 0, 1, optIn);
background.PickNext(60, false);
Check(background.Current.CanAutoReport(optIn, allowUndisplayed: true) && !background.Expired(120, waitForPresentation: true),
    "An opted-in unseen alert survives extended background play.");
background.MarkVisible(120);
Check(!background.Expired(124, waitForPresentation: true) && background.Expired(125, waitForPresentation: true),
    "Refocusing gives the player the full display time to decline.");
Check(!background.Current.CanAutoReport(new object(), allowUndisplayed: true),
    "Returning to focus cannot restore old consent.");

var noPopup = new ErrorPromptPolicy<string>();
noPopup.Record("Unity Log", "First automatic error", "preview", 0, 1, optIn);
noPopup.PickNext(0, true);
Check(!noPopup.Current.CanAutoReport(optIn) && noPopup.Current.CanAutoReport(optIn, allowUndisplayed: true),
    "Only explicitly enabled reporting without an alert can send a never-rendered error.");
noPopup.Complete(5, optIn, reviewedWithoutPopup: true);
noPopup.Record("Unity Log", "First automatic error", "preview", 10, 4, optIn);
Check(noPopup.PickQuiet(10, optIn)?.Count == 4, "Automatic errors without alerts still coalesce repeats.");
var switchedOff = new ErrorPromptPolicy<string>();
switchedOff.Record("Mod", "Visible alert", "reviewable", 0, 1, optIn);
switchedOff.PickNext(0, true);
switchedOff.MarkVisible(1);
Check(!switchedOff.Current.CanAutoReport(new object(), allowUndisplayed: true),
    "Disabling the popup rotates consent and cannot send an already pending alert without review.");

const string meshA = "RuntimeNavMeshBuilder: Source mesh Bark1 is skipped because it does not allow read access";
const string meshB = "RuntimeNavMeshBuilder: Source mesh Bark2 is skipped because it does not allow read access";
const string meshPath = "RuntimeNavMeshBuilder: Source mesh /home/private is skipped because it does not allow read access";
var mesh = new ErrorPromptPolicy<string>();
mesh.Record("Unity Log", meshA, meshA, 0, 1, optIn);
mesh.PickNext(0, true);
mesh.MarkVisible(0);
mesh.Record("Unity Log", meshB, meshB, 2, 3, optIn);
Check(mesh.PickQuiet(2, optIn) == null, "Mesh variants wait for the first alert's decision");
mesh.Complete(5, optIn);
mesh.Record("Unity Log", meshB, meshB, 10, 2, optIn);
mesh.Record("Unity Log", meshA, meshA, 10, 1, optIn);
mesh.PickNext(10, true);
Check(mesh.Current == null, "Simple mesh name variations share the initial alert");
quiet = mesh.PickQuiet(10, optIn);
Check(quiet.Preview == meshB && quiet.Count == 5 && quiet.Consent == optIn,
    "A disclosed mesh family sends distinct repeat evidence without another popup");
mesh.CompleteQuiet(false);
Check(mesh.PickQuiet(15.99, optIn) == null && mesh.PickQuiet(16, optIn).Preview == meshA,
    "Pacing applies across different quiet signatures");
mesh.CompleteQuiet(false);
mesh.Record("Unity Log", meshPath, "unmatched path", 54, 1, optIn);
mesh.PickNext(54, true);
Check(mesh.Current.Preview == "unmatched path", "Only simple mesh names can inherit a disclosed family's consent");

var dismissed = new ErrorPromptPolicy<string>();
dismissed.Record("Unity Log", "Exception (Game.Move)", "first", 0, 1, optIn);
dismissed.PickNext(0, true);
dismissed.MarkVisible(0);
dismissed.Complete(2);
dismissed.Record("Unity Log", "Exception (Game.Move)", "repeat", 3, 1, optIn);
dismissed.Record("Unity Log", "Exception (Game.Build)", "other frame", 3, 1, optIn);
dismissed.PickNext(4, true);
Check(dismissed.Current.Preview == "other frame", "Same exception text from another frame receives a new alert");
Check(dismissed.PickQuiet(48, optIn).Consent == null, "Local or dismissed first choices give no repeat upload consent");

var bounded = new ErrorPromptPolicy<int>();
for (int i = 0; i < ErrorPromptPolicy<int>.SeenCapacity; i++)
{
    bounded.Record("Mod", "Error " + i, i, i * 10, 1);
    bounded.PickNext(i * 10, true);
    bounded.MarkVisible(i * 10);
    bounded.Complete(i * 10 + 5);
}
for (int i = 0; i <= ErrorPromptPolicy<int>.QuietCapacity; i++)
    bounded.Record("Mod", "Error " + i, i, 6000, 1);
Check(bounded.RepeatDropped == 1, "Quiet capacity overflow is counted");
bounded.Record("Mod", "Overflowing first alert", -1, 6000, 1);
bounded.PickNext(6000, true);
Check(bounded.Current == null && bounded.RepeatDropped == 2, "Seen capacity avoids re-alerting or silent overflow");

Console.WriteLine($"Passed {passed} error prompt policy checks.");

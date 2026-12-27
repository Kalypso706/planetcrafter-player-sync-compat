using System;
using PlanetCrafterPlayerSync;
using static PlanetCrafterPlayerSync.DroneTaskPhase;

internal static class Program
{
    private sealed class Task
    {
        public override bool Equals(object obj) => obj is Task;
        public override int GetHashCode() => 1;
    }

    private static int passed;

    private static void Check(bool valid, string purpose)
    {
        if (!valid) throw new InvalidOperationException(purpose);
        passed++;
    }

    private static void Main()
    {
        TaskHistory();
        ProofWindow();
        Console.WriteLine($"PASS {passed} drone cargo observation checks");
    }

    private static void Step(DroneCargoTrace<Task, object> trace, Task task, object item,
        DroneTaskPhase from, DroneTaskPhase to) => trace.Transition(task, item, from, to, to, true);

    private static void Carry(DroneCargoTrace<Task, object> trace, Task task, object item)
    {
        Step(trace, task, item, Unassigned, ToSupply);
        Step(trace, task, item, ToSupply, Loading);
        Step(trace, task, item, Loading, ToDemand);
    }

    private static void TaskHistory()
    {
        var trace = new DroneCargoTrace<Task, object>(2);
        var first = new Task();
        var replacement = new Task();
        var item = new object();
        var other = new object();

        Carry(trace, first, item);
        Step(trace, first, item, ToDemand, Done);
        Step(trace, first, item, Done, Done);
        Check(trace.Candidates == 1, "repeated Done does not produce a second candidate");
        Check(!trace.TakeEnding(replacement, item, Done), "another task with equal value cannot borrow the history");
        Check(trace.TakeEnding(first, item, Done), "ordered transit ending qualifies once");
        Check(!trace.TakeEnding(first, item, Done), "the same task cannot report twice");

        Carry(trace, first, item);
        Step(trace, first, item, ToDemand, Unloading);
        Step(trace, first, item, Unloading, Done);
        Check(!trace.TakeEnding(first, item, Done), "ordinary unloading invalidates a future loss match");
        Step(trace, first, item, ToDemand, Done);
        Check(!trace.TakeEnding(first, item, Done), "a missing pickup history cannot be reconstructed");

        Carry(trace, first, item);
        trace.Transition(first, item, ToDemand, Done, Done, false);
        Check(!trace.TakeEnding(first, item, Done), "a suppressed or failed original retires the history");
        Carry(trace, first, item);
        trace.Transition(first, item, ToDemand, Unloading, Done, true);
        Check(!trace.TakeEnding(first, item, Done), "post-state must match the intended transition");
        Carry(trace, first, item);
        Step(trace, first, other, ToDemand, Done);
        Check(!trace.TakeEnding(first, other, Done), "changing item mid-task invalidates the history");
        Carry(trace, first, item);
        Step(trace, first, item, ToDemand, Done);
        Check(!trace.TakeEnding(first, other, Done), "different first cargo cannot inherit the task");

        Carry(trace, first, item);
        Step(trace, first, item, ToDemand, Done);
        trace.Reset();
        Check(!trace.TakeEnding(first, item, Done) && trace.Retired == 1, "world or consent reset retires traces");
        Carry(trace, first, item);
        Carry(trace, replacement, other);
        var third = new Task();
        Carry(trace, third, item);
        Check(trace.Evicted == 1, "full table accounts for the displaced trace");
        Step(trace, first, item, ToDemand, Done);
        Check(!trace.TakeEnding(first, item, Done), "evicted evidence cannot qualify");
        Step(trace, replacement, other, ToDemand, Done);
        Check(trace.TakeEnding(replacement, other, Done), "second reference retains independent history");
    }

    private static void ProofWindow()
    {
        DroneCargoExecution proof = default;
        Check(proof.Direct, "unentered window accepts a direct operation");
        Check(!proof.BeginDestroy(false), "unrelated destroy does not match");
        Check(!proof.Direct && !proof.BeginDestroy(true), "nested destroy does not match even for the cargo");
        proof.EndDestroy(false, false);
        proof.EndDestroy(false, false);
        Check(!proof.Confirm(true, true, true), "no confirmation from an unrelated branch");
        Check(proof.BeginDestroy(true), "direct exact destruction matches");
        Check(!proof.Confirm(true, true, true), "confirmation waits for destruction to finish");
        proof.EndDestroy(true, true);
        Check(proof.Confirm(true, true, true), "confirmed original loss in the same world");
        Check(!proof.Confirm(true, false, true), "world or consent replacement prevents reporting");
        Check(!proof.Confirm(false, true, true), "suppressed or faulted ending prevents reporting");
        Check(!proof.Confirm(true, true, false), "a restored registry or cargo entry prevents reporting");

        Check(!proof.BeginDestroy(true), "a repeat exact destruction is ambiguous");
        proof.EndDestroy(false, false);
        Check(!proof.Confirm(true, true, true), "ambiguous repeated destruction prevents reporting");

        proof = default;
        Check(proof.BeginDestroy(true), "a fresh ending starts its own evidence window");
        proof.EndDestroy(true, false);
        Check(!proof.Confirm(true, true, true), "a suppressed or unchanged destroy cannot be retroactively inferred");
    }
}

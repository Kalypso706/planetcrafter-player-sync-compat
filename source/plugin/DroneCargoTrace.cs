using System;
using System.Collections.Generic;
using System.Runtime.CompilerServices;

namespace PlanetCrafterPlayerSync
{
    // Numeric states of the reviewed LogisticData.TaskState.
    internal enum DroneTaskPhase { Unassigned = 0, ToSupply = 1, ToDemand = 2, Loading = 3, Unloading = 4, Done = 5 }

    internal sealed class DroneCargoTrace<TTask, TItem> where TTask : class where TItem : class
    {
        private sealed class ByReference : IEqualityComparer<TTask>
        {
            public bool Equals(TTask first, TTask second) => ReferenceEquals(first, second);
            public int GetHashCode(TTask value) => RuntimeHelpers.GetHashCode(value);
        }

        private struct Entry
        {
            internal TTask Task;
            internal TItem Item;
            internal DroneTaskPhase Phase;
        }

        private readonly Entry[] entries;
        private readonly Dictionary<TTask, int> slots;
        private int next;
        internal long Unresolved { get; private set; }
        internal long Evicted { get; private set; }
        internal long Retired { get; private set; }
        internal long Candidates { get; private set; }

        internal DroneCargoTrace(int capacity)
        {
            entries = new Entry[capacity];
            slots = new Dictionary<TTask, int>(capacity, new ByReference());
        }

        internal void Transition(TTask task, TItem item, DroneTaskPhase from, DroneTaskPhase requested,
            DroneTaskPhase after, bool succeeded)
        {
            if (!slots.TryGetValue(task, out int index))
            {
                if (succeeded && item != null && from == DroneTaskPhase.Unassigned &&
                    after == DroneTaskPhase.ToSupply && after == requested)
                {
                    if (entries[next].Task != null)
                    {
                        slots.Remove(entries[next].Task);
                        Evicted++;
                    }
                    entries[next] = new Entry { Task = task, Item = item, Phase = after };
                    slots.Add(task, next);
                    next = (next + 1) % entries.Length;
                }
                return;
            }

            ref var entry = ref entries[index];
            if (!succeeded || requested != after || entry.Phase != from || !ReferenceEquals(entry.Item, item))
            {
                Unresolved++;
                Remove(index);
                return;
            }

            if (from == after) return;
            if ((from == DroneTaskPhase.ToSupply && after == DroneTaskPhase.Loading) ||
                (from == DroneTaskPhase.Loading && after == DroneTaskPhase.ToDemand) ||
                (from == DroneTaskPhase.ToDemand && after == DroneTaskPhase.Done))
            {
                entry.Phase = after;
                if (after == DroneTaskPhase.Done) Candidates++;
                return;
            }

            // A normal unload makes all later destruction ineligible.
            if (after != DroneTaskPhase.Unloading && after != DroneTaskPhase.Done) Unresolved++;
            Remove(index);
        }

        internal bool TakeEnding(TTask task, TItem item, DroneTaskPhase phase)
        {
            if (!slots.TryGetValue(task, out int index)) return false;
            var entry = entries[index];
            Remove(index);
            bool candidate = entry.Phase == DroneTaskPhase.Done && phase == entry.Phase &&
                ReferenceEquals(entry.Item, item);
            if (!candidate && (entry.Phase == DroneTaskPhase.Done || entry.Phase == DroneTaskPhase.ToDemand))
                Unresolved++;
            return candidate;
        }

        private void Remove(int index)
        {
            slots.Remove(entries[index].Task);
            entries[index] = default;
        }

        internal void Reset()
        {
            if (slots.Count == 0) return;
            Retired += slots.Count;
            slots.Clear();
            Array.Clear(entries, 0, entries.Length);
            next = 0;
        }
    }

    // One ending's synchronous destruction frame. A nested destruction is
    // excluded even if its object happens to equal the expected cargo.
    internal struct DroneCargoExecution
    {
        private int depth;
        private bool attempted, removed, failed;

        internal bool BeginDestroy(bool isExactCargo)
        {
            bool direct = depth++ == 0;
            if (!isExactCargo || !direct) return false;
            if (attempted)
            {
                failed = true;
                return false;
            }
            attempted = true;
            return true;
        }

        internal bool Direct => depth == 0;

        internal void EndDestroy(bool matched, bool removedFromRegistryAndCargo)
        {
            depth--;
            if (matched) removed = removedFromRegistryAndCargo;
        }

        internal bool Confirm(bool succeeded, bool sameScope, bool stillRemoved) =>
            depth == 0 && removed && !failed && succeeded && sameScope && stillRemoved;
    }
}

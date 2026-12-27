using System;
using System.Collections.Generic;

namespace ExchangeShuttleControl
{
    internal enum CargoDisposition { Delivered, Retained, Missing, Ambiguous }

    internal static class ShuttleCargoPolicy
    {
        internal static bool Fits(int slots, int stackSize, IReadOnlyDictionary<string, int> current,
            IReadOnlyDictionary<string, int> added)
        {
            var space = new StackSpace(slots, stackSize);
            foreach (var item in current)
                space.Count(item.Key, item.Value);
            foreach (var item in added)
                if (!space.TryAdd(item.Key, item.Value))
                    return false;
            return space.Used <= slots;
        }

        internal static CargoDisposition Classify(bool inSource, int receivingOccurrences)
        {
            if (receivingOccurrences > 1 || (inSource && receivingOccurrences != 0))
                return CargoDisposition.Ambiguous;
            if (inSource)
                return CargoDisposition.Retained;
            return receivingOccurrences == 1 ? CargoDisposition.Delivered : CargoDisposition.Missing;
        }

        internal sealed class StackSpace
        {
            private readonly int slots;
            private readonly int stackSize;
            private readonly Dictionary<string, long> counts = new Dictionary<string, long>(StringComparer.Ordinal);
            internal long Used { get; private set; }

            internal StackSpace(int slots, int stackSize)
            {
                if (slots < 0)
                    throw new ArgumentOutOfRangeException(nameof(slots));
                if (stackSize < 1)
                    throw new ArgumentOutOfRangeException(nameof(stackSize));
                this.slots = slots;
                this.stackSize = stackSize;
            }

            private long Stacks(long count) => (count + stackSize - 1) / stackSize;

            internal void Count(string key, int count)
            {
                if (count < 0)
                    throw new ArgumentOutOfRangeException(nameof(count));
                counts.TryGetValue(key, out long original);
                long next = original + count;
                counts[key] = next;
                Used += Stacks(next) - Stacks(original);
            }

            internal bool TryAdd(string key, int count = 1)
            {
                if (count < 0)
                    return false;
                counts.TryGetValue(key, out long original);
                if (Used + Stacks(original + count) - Stacks(original) > slots)
                    return false;
                Count(key, count);
                return true;
            }
        }
    }
}

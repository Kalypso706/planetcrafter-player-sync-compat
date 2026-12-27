using System;
using System.Collections.Generic;

namespace TradeRocketStacks
{
    internal enum OrderCapacityResult
    {
        Allowed,
        NoSpace,
        OrderLimit,
        Invalid
    }

    internal static class TradeOrderCapacity
    {
        // The game sends one hash per item and rebuilds the synchronized
        // group list on every edit. Bound that work and the resulting payload.
        internal const int MaximumOrderItems = 500;

        internal static OrderCapacityResult Check<T>(
            Dictionary<T, int> order,
            T item,
            int delta,
            int slots,
            int stackSize,
            Func<T, int> price,
            out int currentCount)
        {
            currentCount = 0;
            if (order == null || ReferenceEquals(item, null) || delta <= 0 || slots <= 0 || stackSize <= 1)
                return OrderCapacityResult.Invalid;

            long count = 0;
            long cost = 0;
            long occupied = 0;
            bool found = false;
            foreach (var line in order)
            {
                if (line.Value < 0)
                    return OrderCapacityResult.Invalid;
                count += line.Value;
                long quantity = line.Value;
                if (order.Comparer.Equals(line.Key, item))
                {
                    quantity += delta;
                    found = true;
                }
                if (!Accumulate(line.Key, quantity, stackSize, price, ref cost, ref occupied))
                    return OrderCapacityResult.Invalid;
            }
            if (!found)
            {
                // The game only adds a previously absent group on a +1 click.
                if (delta != 1 || !Accumulate(item, delta, stackSize, price, ref cost, ref occupied))
                    return OrderCapacityResult.Invalid;
            }
            if (count + delta > MaximumOrderItems)
                return OrderCapacityResult.OrderLimit;
            if (occupied > slots)
                return OrderCapacityResult.NoSpace;
            currentCount = (int)count;
            return OrderCapacityResult.Allowed;
        }

        private static bool Accumulate<T>(T group, long quantity, int stackSize, Func<T, int> price,
            ref long cost, ref long occupied)
        {
            int unitPrice = price(group);
            if (unitPrice < 0 || quantity > int.MaxValue)
                return false;
            cost += unitPrice * quantity;
            occupied += (quantity + stackSize - 1) / stackSize;
            return cost <= int.MaxValue;
        }
    }
}

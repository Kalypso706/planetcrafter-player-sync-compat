using System;
using System.Collections.Generic;
using System.Globalization;

namespace TradeRocketStacks
{
    internal sealed class BulkFeedRoute
    {
        internal int ExchangeId { get; }
        internal int TradeId { get; }
        internal bool SourceDemand { get; }
        internal bool MatchDestinationDemand { get; }
        private readonly HashSet<string> items;

        private BulkFeedRoute(int exchangeId, int tradeId, bool sourceDemand, bool matchDestinationDemand, HashSet<string> items)
        {
            ExchangeId = exchangeId;
            TradeId = tradeId;
            SourceDemand = sourceDemand;
            MatchDestinationDemand = matchDestinationDemand;
            this.items = items;
        }

        internal bool Selects(string itemId, bool sourceDemand, bool destinationDemand)
        {
            if (string.IsNullOrEmpty(itemId))
                return false;
            if (SourceDemand)
                return !MatchDestinationDemand || sourceDemand && destinationDemand;
            return items.Contains(itemId);
        }

        internal static BulkFeedRoute[] ParseList(string setting)
        {
            if (string.IsNullOrWhiteSpace(setting) || setting.Length > 4096)
                return null;

            string[] entries = setting.Split(';');
            if (entries.Length > 8)
                return null;

            var routes = new BulkFeedRoute[entries.Length];
            var endpoints = new HashSet<(int, int)>();
            for (int i = 0; i < entries.Length; i++)
            {
                BulkFeedRoute route = Parse(entries[i]);
                if (route == null || !endpoints.Add((route.ExchangeId, route.TradeId)))
                    return null;
                routes[i] = route;
            }
            return routes;
        }

        internal static BulkFeedRoute Parse(string setting)
        {
            if (string.IsNullOrWhiteSpace(setting) || setting.Length > 4096)
                return null;

            string[] routeAndGoods = setting.Split(':');
            if (routeAndGoods.Length != 2)
                return null;

            string[] ids = routeAndGoods[0].Split('>');
            if (ids.Length != 2 ||
                !int.TryParse(ids[0].Trim(), NumberStyles.None, CultureInfo.InvariantCulture, out int exchangeId) ||
                !int.TryParse(ids[1].Trim(), NumberStyles.None, CultureInfo.InvariantCulture, out int tradeId) ||
                exchangeId <= 0 || tradeId <= 0 || exchangeId == tradeId)
                return null;

            string goods = routeAndGoods[1].Trim();
            if (goods == "*" || goods == "&")
                return new BulkFeedRoute(exchangeId, tradeId, true, goods == "&", null);

            string[] groupIds = goods.Split(',');
            if (groupIds.Length > 32)
                return null;

            var items = new HashSet<string>(StringComparer.Ordinal);
            foreach (string entry in groupIds)
            {
                string item = entry.Trim();
                if (item.Length == 0 || item.Length > 80 || item.Contains("*") || item.Contains("&") || !items.Add(item))
                    return null;
            }
            return new BulkFeedRoute(exchangeId, tradeId, false, false, items);
        }
    }

    internal enum BulkFeedTransferResult
    {
        Moved,
        Rejected,
        Ambiguous
    }

    internal static class BulkFeedPolicy
    {
        internal static long SlotsFor(int quantity, int stackSize) =>
            ((long)quantity + stackSize - 1) / stackSize;

        internal static bool WithinBatch(int attempted, int limit) =>
            attempted >= 0 && attempted < limit;

        internal static int EligibleQuantity(int sourceCount, int reserve, int destinationCount, int itemLimit)
        {
            if (sourceCount <= 0 || reserve < 0 || destinationCount < 0 || itemLimit <= destinationCount)
                return 0;

            return Math.Max(0, Math.Min(sourceCount - reserve, itemLimit - destinationCount));
        }

        internal static bool CanAdd(int sameGroupCount, int stackSize, long usedSlots, int slots, long cargoValue, int unitValue)
        {
            if (sameGroupCount < 0 || sameGroupCount == int.MaxValue || stackSize < 2 ||
                usedSlots < 0 || slots < 1 || unitValue < 1 || cargoValue < 0 || cargoValue > int.MaxValue)
                return false;

            return usedSlots - SlotsFor(sameGroupCount, stackSize) + SlotsFor(sameGroupCount + 1, stackSize) <= slots &&
                cargoValue + unitValue <= int.MaxValue;
        }

        internal static BulkFeedTransferResult Classify(bool callbackAccepted, bool stillInExchange, bool nowInTrade)
        {
            if (callbackAccepted && !stillInExchange && nowInTrade)
                return BulkFeedTransferResult.Moved;

            return !callbackAccepted && stillInExchange && !nowInTrade
                ? BulkFeedTransferResult.Rejected
                : BulkFeedTransferResult.Ambiguous;
        }
    }
}

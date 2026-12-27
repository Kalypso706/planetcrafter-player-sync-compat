using System;
using System.Globalization;

namespace PlanetCrafterPlayerSync
{
    internal static class PowerReadout
    {
        // HUD Metrics 1.1.0 has already applied the game's units and rounding.
        internal static string Format(string value)
        {
            if (string.IsNullOrEmpty(value) || value.Length > 80 ||
                !value.EndsWith(" kW", StringComparison.Ordinal)) return value;
            const string minus = " kW - ", equals = " kW = ";
            int split = value.IndexOf(minus, StringComparison.Ordinal);
            int end = value.IndexOf(equals, StringComparison.Ordinal);
            if (split <= 0 || end <= split + minus.Length || end + equals.Length >= value.Length - 3)
                return value;
            var culture = CultureInfo.InvariantCulture;
            string capacity = value.Substring(0, split);
            string used = value.Substring(split + minus.Length, end - split - minus.Length);
            if (!long.TryParse(capacity, NumberStyles.None, culture, out long available) ||
                !long.TryParse(used, NumberStyles.None, culture, out long demand) ||
                value.Substring(end + equals.Length) != (available - demand).ToString(culture) + " kW")
                return value;
            return used + " kW / " + capacity + " kW";
        }
    }
}

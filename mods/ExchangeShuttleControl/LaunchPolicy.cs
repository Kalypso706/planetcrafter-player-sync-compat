namespace ExchangeShuttleControl
{
    internal enum ShuttleLaunchMode
    {
        Native,
        ItemCount,
        Disabled
    }

    internal static class LaunchPolicy
    {
        internal const int MinimumThreshold = 1;
        internal const int MaximumThreshold = 10000;
        internal const float DockingDelay = 5f;

        internal static bool ShouldLaunch(ShuttleLaunchMode mode, bool serverReady, bool docked,
            bool autoLaunchEnabled, int cargoCount, int itemThreshold, float secondsDocked)
        {
            itemThreshold = System.Math.Min(MaximumThreshold, System.Math.Max(MinimumThreshold, itemThreshold));
            return mode == ShuttleLaunchMode.ItemCount && serverReady && docked && autoLaunchEnabled &&
                cargoCount >= itemThreshold && secondsDocked >= DockingDelay;
        }
    }
}

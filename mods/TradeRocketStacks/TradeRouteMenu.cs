using BepInEx.Configuration;
using BepInEx.Logging;
using ModConfMenu.Core;
using ModConfMenu.Model;

namespace TradeRocketStacks
{
    // Only called after BepInEx reports that the optional menu is loaded.
    internal static class TradeRouteMenu
    {
        internal static TradeRouteWindow Register(string pluginId, ConfigFile config, ManualLogSource log)
        {
            var window = new TradeRouteWindow(config, log, () => ModConfMenuCore.IsOpen,
                () => TradeRouteWindow.FindMenuRoot(typeof(ModConfMenuCore)));
            if (ModConfMenuCore.RegisterAction(pluginId, new ModAction
            {
                Id = "bulk-feed",
                LabelEn = "Configure Bulk Feed",
                LabelZh = "配置批量供货",
                Invoke = () => window.Open()
            }))
            {
                return window;
            }
            window.Dispose();
            return null;
        }

        internal static void Unregister(string pluginId) => ModConfMenuCore.UnregisterActions(pluginId);
    }
}

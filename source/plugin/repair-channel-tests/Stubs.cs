using System;
using System.Threading;

namespace BepInEx.Logging
{
    internal sealed class ManualLogSource
    {
        internal void LogInfo(object value) { }
        internal void LogWarning(object value) { }
    }
}

namespace PlanetCrafterPlayerSync
{
    internal static class ErrorDelivery
    {
        internal static string Exchange(string path, string payload, string csrf, int deadline, int max,
            CancellationToken token) =>
            throw new InvalidOperationException("The repair channel fixture uses an injected transport.");
    }
}

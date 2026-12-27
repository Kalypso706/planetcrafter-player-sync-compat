using System;
using System.Collections.Generic;

namespace PlanetCrafterPlayerSync
{
    internal enum DeliveryEndpoint { Unrelated, Ambiguous, Current }
    internal enum DeliveryEvidence { Idle, Inconclusive, Busy }
    internal enum DeliveryMove { Permit, Busy, SnapshotChanged, HostRequired, CheckUnavailable }

    internal static class DroneDeliveryPolicy
    {
        internal const int MaxTasks = 4096;
        internal const int MaxDrones = 4096;
        internal const int MaxLinkedInventories = 32;
        internal const int MaxSnapshotItems = 4096;

        internal static DeliveryEndpoint Match(int currentId, object current, int taskId, object task)
        {
            if (currentId <= 0 || taskId != currentId || task == null)
                return DeliveryEndpoint.Unrelated;
            return ReferenceEquals(current, task) ? DeliveryEndpoint.Current : DeliveryEndpoint.Ambiguous;
        }

        internal static DeliveryEvidence Task(DeliveryEndpoint endpoint, int state, bool? cargo, bool fleet)
        {
            if (endpoint == DeliveryEndpoint.Unrelated)
                return DeliveryEvidence.Idle;
            if (state < 0 || state > 5)
                return DeliveryEvidence.Inconclusive;
            if (state == 0 || state == 5)
            {
                // A task can still be present on the drone after disappearing
                // from the global table or being marked Done. Cargo can remain.
                if (!fleet || cargo == false)
                    return DeliveryEvidence.Idle;
                if (cargo == null)
                    return DeliveryEvidence.Inconclusive;
            }
            return endpoint == DeliveryEndpoint.Current ? DeliveryEvidence.Busy : DeliveryEvidence.Inconclusive;
        }

        internal static DeliveryMove Decide(bool guest, bool guestDestination, bool knownLogistics,
            bool snapshotCurrent, DeliveryEvidence evidence)
        {
            if (!snapshotCurrent)
                return DeliveryMove.SnapshotChanged;
            if (guest)
                return guestDestination ? DeliveryMove.HostRequired : DeliveryMove.Permit;
            if (evidence == DeliveryEvidence.Busy)
                return DeliveryMove.Busy;
            if (evidence == DeliveryEvidence.Inconclusive && knownLogistics)
                return DeliveryMove.CheckUnavailable;
            return DeliveryMove.Permit;
        }

        internal static bool SameSnapshot<T>(IReadOnlyList<T> saved, IReadOnlyList<T> current) where T : class
        {
            if (current == null || current.Count > MaxSnapshotItems || (saved?.Count ?? 0) != current.Count)
                return false;
            for (int i = 0; i < current.Count; i++)
                if (current[i] == null || !ReferenceEquals(saved[i], current[i]))
                    return false;
            return true;
        }
    }
}

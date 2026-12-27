using System;
using System.Reflection;
using PlanetCrafterPlayerSync;

namespace FixtureModules
{
    public abstract class FixtureRepair : IPlayerSyncRepairModule
    {
        private PropertyInfo property;
        private int original;
        private bool captured;
        protected abstract int Replacement { get; }

        public void Apply(PlayerSyncRepairContext target)
        {
            property = target.TargetInstance.GetType().GetProperty("RepairValue");
            original = (int)property.GetValue(target.TargetInstance);
            captured = true;
            property.SetValue(target.TargetInstance, Replacement);
            if (Equals(target.TargetInstance.GetType().GetProperty("FailApplyValue")?.GetValue(target.TargetInstance), Replacement))
                throw new InvalidOperationException("Fixture fault after mutation.");
        }

        public bool VerifyApplied(PlayerSyncRepairContext target) =>
            captured && Equals(property.GetValue(target.TargetInstance), Replacement);

        public void Undo(PlayerSyncRepairContext target)
        {
            if (Equals(target.TargetInstance.GetType().GetProperty("FailUndo")?.GetValue(target.TargetInstance), true))
                throw new InvalidOperationException("Fixture could not undo.");
            if (captured) property.SetValue(target.TargetInstance, original);
        }

        public bool VerifyUndone(PlayerSyncRepairContext target) =>
            !captured || Equals(property.GetValue(target.TargetInstance), original);
    }
}

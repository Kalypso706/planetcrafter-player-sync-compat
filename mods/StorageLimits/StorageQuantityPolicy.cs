internal static class StorageQuantityPolicy
{
    internal static bool CanReceive(int storedAndReserved, int maximum) => storedAndReserved < maximum;

    internal static bool CanDispatch(int stored, int reservedAtSource, int active, int reserve, int batchLimit)
    {
        if (active >= batchLimit) return false;
        return reserve == 0 || stored - reservedAtSource > reserve;
    }
}

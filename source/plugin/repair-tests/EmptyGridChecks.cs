using System;
using PlanetCrafterPlayerSync;

internal static class EmptyGridChecks
{
    internal static void Run(Action<bool, string> check)
    {
        var module = new Guid("40300496-8ff8-4d16-bb4a-13de1143f7b8");
        var code = new byte[130];
        Set(0x12, 0x17, 0x2e, 0x1d);
        Set(0x33, 0x15, 0x7d);
        Set(0x45, 0x2c, 0x39);
        Set(0x53, 0x2c, 0x2b);
        Set(0x6b, 0x16);
        Set(0x80, 0x16, 0x2a);

        check(CollisionPolicy.ReviewedEmptyInventoryGrid(module, code),
            "Reviewed deferred grid branch shape.");
        check(!CollisionPolicy.ReviewedEmptyInventoryGrid(Guid.Empty, code),
            "A different game module needs separate review.");
        check(!CollisionPolicy.ReviewedEmptyInventoryGrid(module, new byte[129]),
            "A differently sized iterator needs separate review.");
        foreach (int offset in new[] { 0x12, 0x14, 0x33, 0x46, 0x54, 0x6b, 0x80, 0x81 })
        {
            byte original = code[offset];
            code[offset] ^= 1;
            check(!CollisionPolicy.ReviewedEmptyInventoryGrid(module, code),
                "Changed resume, navigation, child index or completion cannot match the guard.");
            code[offset] = original;
        }
        check(CollisionPolicy.SkipEmptyInventoryPosition(true, true, 0),
            "Only a live empty grid with a live icon transform skips copying a first-child position.");
        check(!CollisionPolicy.SkipEmptyInventoryPosition(true, true, 1), "A first child can still position the icons.");
        check(!CollisionPolicy.SkipEmptyInventoryPosition(true, true, 40), "A populated grid retains native layout.");
        check(!CollisionPolicy.SkipEmptyInventoryPosition(false, true, 0), "Unknown or dead icons retain native behavior.");
        check(!CollisionPolicy.SkipEmptyInventoryPosition(true, false, 0), "An unknown or dead grid retains native behavior.");
        check(!CollisionPolicy.SkipEmptyInventoryPosition(true, true, -1), "An unknown child count cannot skip positioning.");
        StorageGeometry(check);

        void Set(int offset, params byte[] values) => values.CopyTo(code, offset);
    }

    private static void StorageGeometry(Action<bool, string> check)
    {
        check(CollisionPolicy.StorageGeometry(false, null) == StorageDisplayStop.Detached,
            "A verified detached grid can end the resumed storage display.");
        check(CollisionPolicy.StorageGeometry(false, float.NaN) == StorageDisplayStop.Detached,
            "A detached grid accounts for a single storage display intervention.");
        foreach (float invalid in new[] { 0f, -0f, float.NaN, float.NegativeInfinity, float.PositiveInfinity })
            check(CollisionPolicy.StorageGeometry(true, invalid) == StorageDisplayStop.UndefinedScale,
                "A zero or nonfinite layout divisor can end the resumed storage display.");
        foreach (float finite in new[] { 1f, -1f, float.Epsilon, -float.Epsilon, float.MaxValue })
            check(CollisionPolicy.StorageGeometry(true, finite) == StorageDisplayStop.None,
                "A finite nonzero scale retains its native layout behavior.");
        check(CollisionPolicy.StorageGeometry(true, null) == StorageDisplayStop.None,
            "An unavailable scale check does not establish invalid geometry.");
        check(CollisionPolicy.StorageGeometry(null, 1f) == StorageDisplayStop.None,
            "An unavailable parent check does not establish detachment.");
        check(CollisionPolicy.StorageGeometry(null, 0f) == StorageDisplayStop.UndefinedScale,
            "Independent scale validation can still establish invalid geometry.");
    }
}

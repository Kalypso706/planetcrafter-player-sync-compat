using System;

internal static class LayoutGeometry
{
    internal static bool ShouldSize(bool enabled, float scale, int size) =>
        enabled && scale > 0f && scale < 1f && size > 35;

    internal static int Columns(float cell) => (int)Math.Ceiling(500f / cell);

    internal static int Rows(int count, int columns) => (int)Math.Ceiling((float)count / columns);

    internal static float Extent(int count, float cell, float spacing) =>
        count * cell + (count - 1) * spacing;

    internal static float FlexibleWidth(float width, int padding) =>
        width + padding + .01f; // Keep rounding from subtracting a column in Equipment Extend.

    internal static float EquipmentHeight(int slots, float width, float cell, float spacingX, float spacingY,
                                          int paddingX, int paddingY, int constraint, int constraintCount)
    {
        // Unity GridLayoutGroup.Constraint: Flexible=0, FixedColumnCount=1, FixedRowCount=2.
        int rows = constraint == 2 ? constraintCount : Rows(slots, constraint == 1 ? constraintCount :
            Math.Max(1, (int)Math.Floor((width - paddingX + spacingX) / Math.Max(1f, cell + spacingX))));
        return paddingY + Extent(rows, cell, spacingY);
    }
}

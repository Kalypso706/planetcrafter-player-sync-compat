using System;

int passed = 0;
void Check(bool result, string name)
{
    if (!result) throw new Exception("FAIL " + name);
    passed++;
    Console.WriteLine("PASS " + name);
}

float EquipmentHeight(int slots, float width, float scale, int paddingX = 0, int paddingY = 0,
                      int constraint = 0, int count = 0)
{
    return LayoutGeometry.EquipmentHeight(slots, width, 100f * scale, 3f, 3f, paddingX, paddingY, constraint, count);
}

Check(!LayoutGeometry.ShouldSize(true, .75f, 35), "Small inventory keeps prefab sizing");
Check(!LayoutGeometry.ShouldSize(true, 1f, 91), "Unscaled inventory keeps prefab sizing");
Check(!LayoutGeometry.ShouldSize(false, .75f, 91), "Disabled Storage Customization keeps prefab sizing");
Check(LayoutGeometry.ShouldSize(true, .75f, 91), "Expanded backpack gets scaled geometry");
Check(LayoutGeometry.Columns(75f) == 7 && LayoutGeometry.Rows(91, 7) == 13, "75 percent scale gives 7 by 13");
Check(LayoutGeometry.Columns(65f) == 8 && LayoutGeometry.Rows(91, 8) == 12, "65 percent scale gives 8 by 12");
Check(LayoutGeometry.Extent(7, 75f, 3f) == 543f, "Observed grid width includes slot spacing");
Check(EquipmentHeight(91, 543f, .75f) == 1011f, "Observed grid height suppresses the redundant wrapper");
Check(EquipmentHeight(91, 543f, .75f, 12, 10) > 1021f, "Padding can reduce the number of columns");
Check(EquipmentHeight(91, LayoutGeometry.FlexibleWidth(543f, 12), .75f, 12, 10) == 1021f,
      "Adjusted width preserves the column count with padding");
Check(EquipmentHeight(91, 543f, .75f, constraint: 1, count: 5) == 1479f, "Fixed columns use the configured count");
Check(EquipmentHeight(91, 543f, .75f, constraint: 2, count: 10) == 777f, "Fixed rows use the configured count");

for (int refresh = 1; refresh <= 25; refresh++)
    if (EquipmentHeight(91, LayoutGeometry.FlexibleWidth(543f, 0), .75f) != 1011f)
        throw new Exception("FAIL repeated refresh geometry");
Check(true, "Repeated transfers produce stable geometry");
Check(ViewportGeometry.TryFrame(410, 530, -540, -500, out var frame) &&
      frame.Top == 410 && frame.Bottom == -465 && frame.Height == 875,
      "Panel top and safe bottom determine maximum height");
Check(ViewportGeometry.TryFrame(410, 440, -540, -500, out var inset) && inset.Top == 380,
      "Keep room above the first row for backpack side controls");
Check(ViewportGeometry.TryFrame(385, 530, -320, -500, out var clipped) && clipped.Bottom == -320,
      "Honor ancestor clipping");
Check(!ViewportGeometry.TryFrame(80, 100, 50, 20, out _), "Skip a viewport with no available height");
Check(ViewportGeometry.Range(1011, 875) == 136, "75 percent viewport retains scroll access");
Check(ViewportGeometry.Range(813, 875) == 0, "65 percent viewport shows the whole backpack");
Check(ViewportGeometry.Range(813, 700) == 113, "65 percent needs a wrapper on a shorter screen");
Check(ViewportGeometry.Offset(80, false, 52) == 52, "Clamp offset when a taller viewport shortens the range");
Check(ViewportGeometry.Offset(105, true, 170) == 170, "Keep the bottom row pinned through resize");
Check(ViewportGeometry.Offset(-10, false, 25) == 0, "Clamp a negative offset to the top");
Check(ViewportGeometry.Offset(0, false, 113) == 0, "Top stays at top when scrolling becomes necessary");
Check(ViewportGeometry.Offset(82, false, 113) == 82, "Repeated refresh preserves a middle offset");
Check(ViewportGeometry.TryFrame(315f, 450f, -620f, -635f, out var observed) &&
      observed.Height == 915f && ViewportGeometry.Range(1011f, observed.Height) == 96f,
      "Observed backpack retains the 915-unit viewport and 96-unit scroll range");

var diagnostics = new ViewportDiagnostics();
Check(diagnostics.Record(ViewportSkipReason.MissingPanel, "UiWindowContainer", out var windowType) &&
      windowType == "UiWindowContainer", "First window and reason is logged");
Check(!diagnostics.Record(ViewportSkipReason.MissingPanel, "UiWindowContainer", out _),
      "Repeats update the count without another warning");
Check(diagnostics.Record(ViewportSkipReason.InvalidScale, "UiWindowContainer", out _) &&
      diagnostics.Record(ViewportSkipReason.MissingPanel, "UiWindowCraft", out _),
      "Different reasons and window types each get a counter");
Check(diagnostics.Record(ViewportSkipReason.MissingCanvas, null, out var missingType) && missingType == "Unknown" &&
      !diagnostics.Record(ViewportSkipReason.MissingCanvas, "Custom window/Player", out var invalidType) &&
      invalidType == "Unknown", "Missing or unsafe type names share the Unknown bucket");
Check(diagnostics.Total == 6 && diagnostics.Overflow == 0 &&
      diagnostics.FormatBreakdown() == "UiWindowContainer/MissingPanel:2,UiWindowContainer/InvalidScale:1,UiWindowCraft/MissingPanel:1,Unknown/MissingCanvas:2",
      "Existing status reports the complete breakdown for tracked pairs");

var bounded = new ViewportDiagnostics();
for (int i = 0; i < ViewportDiagnostics.PairLimit; i++)
    Check(bounded.Record(ViewportSkipReason.ProjectionFailed, "UiWindow" + i, out _), "Track pair " + i);
Check(!bounded.Record(ViewportSkipReason.NonPrimaryDisplay, "ExtraWindow", out _) &&
      !bounded.Record(ViewportSkipReason.ProjectionFailed, "UiWindow0", out _) &&
      bounded.Total == ViewportDiagnostics.PairLimit + 2 && bounded.Overflow == 1 &&
      bounded.FormatBreakdown().StartsWith("UiWindow0/ProjectionFailed:2,", StringComparison.Ordinal),
      "Overflow counts excess pairs while existing buckets retain their counts");

Console.WriteLine($"{passed} geometry and diagnostic checks passed.");

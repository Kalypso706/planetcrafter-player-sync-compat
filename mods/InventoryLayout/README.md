# Inventory Layout 1.0.3

The expanded backpack uses the vertical space from below its title to the bottom of the usable HUD. It respects the canvas, screen safe area and any ancestor clipping masks. The sort button and backpack controls follow the top-left slot at its unscrolled position. A viewport change keeps the current distance from the top, or the last row if the player had scrolled to the bottom.

The update preserves the single-scroll-view fix from 1.0.1. Equipment Extend 2.0.2 sees the full grid height before it decides whether to wrap the backpack. Storage Customization 0.7.2 applies its deferred layout. Inventory Layout adjusts that scroll view after the refresh, or creates a viewport if the grid overflows and Storage Customization left it unwrapped. Small inventories, equipment panels, and storage on the other side retain their existing layout.

```text
Refresh → size slots → Equipment Extend overflow check → deferred Storage Customization layout
  → backpack panel and safe-area bounds → position or resize one viewport → pin side controls
  → unsupported check → count by window type and reason → report in BepInEx status
```

The viewport checks run on Unity's main thread, two frames after refresh. The plugin keeps up to eight tracked displays and combines repeated refreshes for the same display. It checks the screen and safe area for changes and rechecks the active panel bounds periodically. In `LogOutput.log`, the counters cover resizing, top alignment, scroll view creation and release, closed displays, combined and dropped checks, unexpected layouts, and failures. Decisions are deterministic.

An unsupported viewport check records the window's component type and the reason the check stopped. Types that cannot be identified use the `Unknown` bucket. The first occurrence of each pair is logged. The breakdown tracks up to 24 pairs, and `unsupportedOverflow` counts cases beyond that limit. `unsupported` counts all skipped checks. These diagnostics use type names and fixed reason codes.

## Build and verify

Run `bash build.sh "$MANAGED" "$CORE"` to build the DLL and ZIP under `build/`.

Run `dotnet run --project tests/GeometryTests.csproj` for the geometry, offset and diagnostic regression checks.

After restarting with this build, test the backpack from both the inventory screen and an open container. Verify that the title and side buttons remain accessible, the right grid stays in place, and the last backpack row can be reached and clicked after transfers in both directions. Test IconScale 0.75 and 0.65, including resolutions where all rows fit and where scrolling is still needed. Test at the top, middle and bottom of the inventory. Check the first `Backpack viewport` log entry for measured height, content height and scroll range.

To roll back, reinstall the previous Inventory Layout package and restore its profile pin before restarting.

using System;
using System.Reflection;
using BepInEx.Logging;
using SpaceCraft;
using UnityEngine;
using UnityEngine.UI;

internal sealed class BackpackViewport
{
    const string PanelName = "PlayerInventoryContainer";
    const string OwnedName = "InventoryLayoutBackpackScroll";
    const float Tolerance = .25f;
    readonly View[] views = new View[8];
    readonly Vector3[] corners = new Vector3[4];
    ManualLogSource log;
    FieldInfo inventoryField;
    int checkedViews, resized, aligned, created, released, closed, coalesced, dropped;
    int nested, failures;
    readonly ViewportDiagnostics diagnostics = new ViewportDiagnostics();

    sealed class View
    {
        public InventoryDisplayer Display;
        public Inventory Inventory;
        public RectTransform Grid, Clip, Panel;
        public ScrollRect Scroll;
        public bool Pending, Captured, AtBottom, Usable;
        public float PreviousOffset;
        public int Frame, Width, Height;
        public Rect SafeArea;
        public RectTransform OriginalClip;
        public float OriginalClipHeight;
        public Vector3 OriginalClipPosition;
    }

    internal void Configure(ManualLogSource logger, FieldInfo field)
    {
        log = logger;
        inventoryField = field;
        if (inventoryField == null)
            log.LogWarning("Backpack viewport inactive. The display inventory field was not found.");
    }

    internal void CaptureOffset(InventoryDisplayer display)
    {
        try
        {
            var view = Find(display);
            if (view == null || view.Pending || !view.Usable || !view.Scroll || !view.Grid || !view.Clip || !view.Panel)
                return;
            view.PreviousOffset = ReadOffset(view, out float range);
            view.AtBottom = range > Tolerance && range - view.PreviousOffset <= Tolerance;
            view.Captured = true;
        }
        catch (Exception ex) { Failure(ex); }
    }

    internal void Schedule(InventoryDisplayer display, Inventory inventory, RectTransform grid, float height)
    {
        if (inventoryField == null) return;
        var view = Find(display);
        if (view != null && view.Pending) coalesced++;
        if (view == null)
        {
            int free = Array.FindIndex(views, entry => entry == null);
            if (free == -1)
            {
                if (++dropped == 1) log.LogWarning("Backpack viewport check queue is full.");
                return;
            }
            view = new View { Display = display };
            views[free] = view;
        }

        view.Inventory = inventory;
        view.Grid = grid;
        view.Frame = Time.frameCount;
        view.Pending = true;

        // Make room for Storage Customization when its deferred layout will create a scroll view.
        var owned = OwnedScroll(grid);
        if (owned && height > 730f * grid.lossyScale.x)
            ReleaseOwned(owned, grid);
    }

    View Find(InventoryDisplayer display)
    {
        foreach (var view in views)
            if (view != null && view.Display == display) return view;
        return null;
    }

    internal void Tick(bool enabled, float scale)
    {
        for (int i = 0; i < views.Length; i++)
        {
            var view = views[i];
            if (view == null) continue;
            try
            {
                if (!view.Display || !view.Grid || !view.Display.gameObject.activeInHierarchy)
                {
                    Forget(i);
                    closed++;
                    continue;
                }
                if (!LayoutGeometry.ShouldSize(enabled, scale, view.Inventory.GetSize()) ||
                    !InventoryLayout.IsBackpack(view.Inventory) ||
                    !ReferenceEquals(inventoryField.GetValue(view.Display), view.Inventory))
                {
                    Forget(i);
                    continue;
                }
                if (view.Pending && unchecked(Time.frameCount - view.Frame) < 2) continue;

                bool screenChanged = view.Width != Screen.width || view.Height != Screen.height ||
                                     view.SafeArea != Screen.safeArea;
                bool checkLayout = view.Pending || screenChanged || (view.Usable && Time.frameCount % 30 == 0);
                if (checkLayout) Adjust(view);
                if (view.Usable) PinIcons(view);
            }
            catch (Exception ex) { Failure(ex); Forget(i); }
        }
    }

    void Adjust(View view)
    {
        bool refreshed = view.Pending;
        view.Pending = false;
        view.Usable = false;
        view.Width = Screen.width;
        view.Height = Screen.height;
        view.SafeArea = Screen.safeArea;
        var grid = view.Grid;
        var panel = FindPanel(grid);
        if (!panel)
        {
            Skip(view, ViewportSkipReason.MissingPanel);
            return;
        }

        var reason = CheckScroll(grid, out var scroll);
        if (reason != ViewportSkipReason.None)
        {
            Skip(view, reason);
            return;
        }

        reason = CheckFrame(view, panel, scroll, out var frame);
        if (reason != ViewportSkipReason.None)
        {
            Skip(view, reason);
            return;
        }

        view.Panel = panel;
        view.Scroll = scroll;
        view.Clip = scroll ? scroll.viewport : null;
        float previous = view.Captured ? view.PreviousOffset : ReadOffset(view, out _);
        bool atBottom = view.Captured ? view.AtBottom :
            IsAtBottom(previous, view);
        view.Captured = false;
        Bounds(grid, panel, out float gridLow, out float gridHigh);
        float content = gridHigh - gridLow;
        float range = ViewportGeometry.Range(content, frame.Height);

        if (scroll && scroll.name == OwnedName && range <= Tolerance)
        {
            ReleaseOwned(scroll, grid);
            view.Scroll = scroll = null;
            view.Clip = null;
        }
        else if (!scroll && range > Tolerance)
        {
            view.Scroll = scroll = CreateOwned(grid);
            view.Clip = scroll.viewport;
        }

        if (scroll)
        {
            var clip = view.Clip;
            Bounds(clip, panel, out float clipLow, out float clipHigh);
            bool change = Math.Abs(clipHigh - frame.Top) > Tolerance ||
                          Math.Abs(clipHigh - clipLow - frame.Height) > Tolerance;
            float unit = panel.InverseTransformVector(clip.TransformVector(Vector3.up)).y;
            if (!(unit > 0.0001f))
            {
                Skip(view, ViewportSkipReason.InvalidScale);
                return;
            }

            if (change)
            {
                if (scroll.name != OwnedName && view.OriginalClip != clip)
                {
                    view.OriginalClip = clip;
                    view.OriginalClipHeight = clip.rect.height;
                    view.OriginalClipPosition = clip.localPosition;
                }
                clip.SetSizeWithCurrentAnchors(RectTransform.Axis.Vertical, frame.Height / unit);
                MoveTop(clip, panel, frame.Top);
                resized++;
            }

            if (change || refreshed)
            {
                scroll.StopMovement();
                MoveTop(grid, panel, frame.Top + ViewportGeometry.Offset(previous, atBottom, range));
            }
        }
        else if (MoveTop(grid, panel, frame.Top))
        {
            aligned++;
        }

        view.Usable = true;
        if ((refreshed || checkedViews == 0) && (++checkedViews == 1 || checkedViews % 100 == 0))
        {
            log.LogInfo($"Backpack viewport top={frame.Top:F1} bottom={frame.Bottom:F1} height={frame.Height:F1} " +
                        $"content={content:F1} scrollRange={range:F1} views={(scroll ? 1 : 0)}.");
            Stats();
        }
    }

    bool IsAtBottom(float offset, View view)
    {
        if (!view.Scroll) return false;
        ReadOffset(view, out float range);
        return range > Tolerance && range - offset <= Tolerance;
    }

    float ReadOffset(View view, out float range)
    {
        range = 0f;
        if (!view.Scroll || !view.Clip) return 0f;
        Bounds(view.Grid, view.Panel, out float gridLow, out float gridHigh);
        Bounds(view.Clip, view.Panel, out float clipLow, out float clipHigh);
        range = ViewportGeometry.Range(gridHigh - gridLow, clipHigh - clipLow);
        return ViewportGeometry.Offset(gridHigh - clipHigh, false, range);
    }

    void PinIcons(View view)
    {
        if (!view.Display.iconsContainer || view.Grid.childCount == 0) return;
        float offset = ReadOffset(view, out _);
        view.Display.iconsContainer.transform.position =
            view.Grid.GetChild(0).position - view.Panel.TransformVector(Vector3.up * offset);
    }

    static RectTransform FindPanel(RectTransform grid)
    {
        for (var node = grid.parent; node; node = node.parent)
            if (node.name == PanelName) return node as RectTransform;
        return null;
    }

    ViewportSkipReason CheckScroll(RectTransform grid, out ScrollRect scroll)
    {
        scroll = null;
        for (var node = grid.parent; node; node = node.parent)
        {
            var candidate = node.GetComponent<ScrollRect>();
            if (!candidate || !candidate.isActiveAndEnabled) continue;
            if (scroll)
            {
                // Storage Customization may wrap an owned view if its deferred height differs.
                if (candidate.name == OwnedName && candidate.content == grid &&
                    candidate.viewport == candidate.transform && scroll.transform.parent == candidate.transform &&
                    IsStorageScroll(scroll, grid))
                {
                    ReleaseOwned(candidate, (RectTransform)scroll.transform);
                    node = scroll.transform;
                    continue;
                }
                nested++;
                return ViewportSkipReason.NestedScrollViews;
            }
            scroll = candidate;
        }
        return !scroll || scroll == OwnedScroll(grid) || IsStorageScroll(scroll, grid)
            ? ViewportSkipReason.None
            : ViewportSkipReason.UnexpectedScrollView;
    }

    static bool IsStorageScroll(ScrollRect view, RectTransform grid) =>
        view && view.name == "ScrollView" && view.vertical && view.content == grid &&
        view.viewport && view.viewport.name == "Mask" && grid.parent == view.viewport &&
        view.viewport.parent == view.transform && view.viewport.GetComponent<Mask>();

    static ScrollRect OwnedScroll(RectTransform grid)
    {
        if (!grid || !grid.parent || grid.parent.name != OwnedName) return null;
        var scroll = grid.parent.GetComponent<ScrollRect>();
        return scroll && scroll.content == grid && scroll.viewport == grid.parent ? scroll : null;
    }

    ViewportSkipReason CheckFrame(View view, RectTransform panel, ScrollRect scroll, out ViewportGeometry.Frame frame)
    {
        frame = default;
        var canvas = panel.GetComponentInParent<Canvas>()?.rootCanvas;
        if (!canvas || !(canvas.transform is RectTransform root))
            return ViewportSkipReason.MissingCanvas;
        if (canvas.targetDisplay != 0)
            return ViewportSkipReason.NonPrimaryDisplay;

        Camera camera = canvas.renderMode == RenderMode.ScreenSpaceOverlay ? null : canvas.worldCamera;
        if (canvas.renderMode != RenderMode.ScreenSpaceOverlay && !camera)
            return ViewportSkipReason.MissingCamera;

        Rect safe = view.SafeArea;
        var safeBottomPixel = new Vector2(safe.center.x, safe.yMin);
        var safeTopPixel = new Vector2(safe.center.x, safe.yMax);
        if (!RectTransformUtility.ScreenPointToLocalPointInRectangle(panel, safeBottomPixel, camera, out var safeBottom) ||
            !RectTransformUtility.ScreenPointToLocalPointInRectangle(panel, safeTopPixel, camera, out var safeTop))
            return ViewportSkipReason.ProjectionFailed;

        Bounds(panel, panel, out _, out float panelTop);
        Bounds(root, panel, out float clipBottom, out float clipTop);
        var outside = scroll ? scroll.transform.parent : view.Grid.parent;
        for (var node = outside; node && node != root; node = node.parent)
        {
            if (!(node is RectTransform rect)) continue;
            var spriteMask = node.GetComponent<Mask>();
            var rectMask = node.GetComponent<RectMask2D>();
            if (!(spriteMask && spriteMask.isActiveAndEnabled) && !(rectMask && rectMask.isActiveAndEnabled))
                continue;
            Bounds(rect, panel, out float maskBottom, out float maskTop);
            if (rectMask && rectMask.isActiveAndEnabled)
            {
                float unit = panel.InverseTransformVector(rect.TransformVector(Vector3.up)).y;
                maskBottom += rectMask.padding.y * unit;
                maskTop -= rectMask.padding.w * unit;
            }
            clipBottom = Math.Max(clipBottom, maskBottom);
            clipTop = Math.Min(clipTop, maskTop);
        }

        return ViewportGeometry.TryFrame(Math.Min(panelTop, clipTop), safeTop.y, clipBottom, safeBottom.y, out frame)
            ? ViewportSkipReason.None
            : ViewportSkipReason.NoUsableHeight;
    }

    void Bounds(RectTransform rect, RectTransform basis, out float bottom, out float top)
    {
        rect.GetWorldCorners(corners);
        bottom = float.PositiveInfinity;
        top = float.NegativeInfinity;
        foreach (var corner in corners)
        {
            float y = basis.InverseTransformPoint(corner).y;
            bottom = Math.Min(bottom, y);
            top = Math.Max(top, y);
        }
    }

    bool MoveTop(RectTransform rect, RectTransform basis, float top)
    {
        Bounds(rect, basis, out _, out float current);
        float delta = top - current;
        if (Math.Abs(delta) <= Tolerance) return false;
        rect.position += basis.TransformVector(Vector3.up * delta);
        return true;
    }

    ScrollRect CreateOwned(RectTransform grid)
    {
        var wrapper = new GameObject(OwnedName, typeof(RectTransform), typeof(Image),
                                     typeof(RectMask2D), typeof(ScrollRect));
        var rect = (RectTransform)wrapper.transform;
        var parent = grid.parent;
        int index = grid.GetSiblingIndex();
        rect.SetParent(parent, false);
        rect.SetSiblingIndex(index);
        rect.position = grid.position;
        rect.sizeDelta = grid.rect.size;
        rect.localScale = grid.localScale;
        var image = wrapper.GetComponent<Image>();
        image.color = Color.clear;
        image.raycastTarget = true;
        grid.SetParent(rect, true);
        var scroll = wrapper.GetComponent<ScrollRect>();
        scroll.viewport = rect;
        scroll.content = grid;
        scroll.horizontal = false;
        scroll.vertical = true;
        scroll.movementType = ScrollRect.MovementType.Clamped;
        scroll.inertia = false;
        scroll.scrollSensitivity = 10f;
        created++;
        return scroll;
    }

    void ReleaseOwned(ScrollRect scroll, RectTransform child)
    {
        int index = scroll.transform.GetSiblingIndex();
        child.SetParent(scroll.transform.parent, true);
        child.SetSiblingIndex(index);
        scroll.gameObject.SetActive(false);
        UnityEngine.Object.Destroy(scroll.gameObject);
        released++;
    }

    internal void StopTracking(InventoryDisplayer display)
    {
        for (int i = 0; i < views.Length; i++)
            if (views[i] != null && views[i].Display == display) Forget(i);
    }

    void Forget(int index)
    {
        var view = views[index];
        views[index] = null;
        if (view == null) return;
        if (view.Grid)
        {
            var owned = OwnedScroll(view.Grid);
            if (owned) ReleaseOwned(owned, view.Grid);
        }
        if (view.OriginalClip)
        {
            view.OriginalClip.SetSizeWithCurrentAnchors(RectTransform.Axis.Vertical, view.OriginalClipHeight);
            view.OriginalClip.localPosition = view.OriginalClipPosition;
        }
    }

    void Failure(Exception ex)
    {
        if (++failures == 1) log.LogWarning("Backpack viewport adjustment failed. " + ex);
    }

    void Skip(View view, ViewportSkipReason reason)
    {
        view.Captured = false;
        UiWindow window = view.Display.GetComponentInParent<UiWindow>();
        string typeName = window ? window.GetType().Name : null;
        if (diagnostics.Record(reason, typeName, out var windowType))
            log.LogWarning($"Backpack viewport skipped. Window={windowType} reason={reason}.");
    }

    void Stats() => log.LogInfo(
        $"backpackChecks={checkedViews} resized={resized} topAligned={aligned} ownedCreated={created} ownedReleased={released} " +
        $"closed={closed} coalesced={coalesced} dropped={dropped} unsupported={diagnostics.Total} nested={nested} failures={failures} " +
        $"unsupportedOverflow={diagnostics.Overflow} unsupportedByWindow={diagnostics.FormatBreakdown()}");

    internal void Stop()
    {
        for (int i = 0; i < views.Length; i++) Forget(i);
        Stats();
    }
}

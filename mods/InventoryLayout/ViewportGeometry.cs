using System;

internal static class ViewportGeometry
{
    internal const float BottomInset = 35f;
    internal const float ControlHeadroom = 60f;

    internal struct Frame
    {
        internal float Top, Bottom;
        internal float Height => Top - Bottom;
    }

    internal static bool TryFrame(float panelTop, float safeTop, float clipBottom, float safeBottom, out Frame frame)
    {
        frame = new Frame
        {
            Top = Math.Min(panelTop, safeTop - ControlHeadroom),
            Bottom = Math.Max(clipBottom, safeBottom + BottomInset)
        };
        return frame.Height > 1f && !float.IsInfinity(frame.Height);
    }

    internal static float Range(float contentHeight, float viewportHeight) =>
        Math.Max(0f, contentHeight - viewportHeight);

    internal static float Offset(float previous, bool atBottom, float range) =>
        atBottom ? range : Math.Max(0f, Math.Min(previous, range));
}

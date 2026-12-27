using UnityEngine;
using UnityEngine.UI;

internal sealed class ModTheme
{
    internal readonly Color Panel, Field, Accent, Text, Muted, Warning;
    internal readonly Font Font;
    readonly ColorBlock buttonColors;

    ModTheme(Color panel, Color accent, Font font, ColorBlock states)
    {
        Panel = panel;
        Field = Color.Lerp(panel, Color.white, .09f);
        Accent = accent;
        Text = new Color32(244, 249, 251, 255);
        Muted = Color.Lerp(Text, Panel, .26f);
        Warning = new Color32(137, 64, 56, 255);
        Font = font;
        buttonColors = states;
    }

    internal static ModTheme Capture(Component window)
    {
        Color panel = new Color32(19, 33, 44, 255);
        Color accent = new Color32(35, 105, 114, 255);
        Font font = null;
        var states = ColorBlock.defaultColorBlock;
        if (window)
        {
            float largestArea = 0f;
            foreach (var image in window.GetComponentsInChildren<Image>())
            {
                Color candidate = image.color;
                if (candidate.a < .6f || candidate.grayscale < .04f || candidate.grayscale > .4f)
                    continue;
                var rect = image.rectTransform.rect;
                float area = rect.width * rect.height;
                if (area < 10000f || area <= largestArea) continue;
                panel = Opaque(candidate);
                largestArea = area;
            }

            foreach (var button in window.GetComponentsInChildren<Button>())
            {
                if (!button.targetGraphic || !button.interactable) continue;
                states = button.colors;
                var fill = button.targetGraphic.color;
                if (fill.a < .6f || fill.grayscale < .05f) continue;
                Color.RGBToHSV(fill, out float hue, out float saturation, out float value);
                if (saturation < .18f) continue;
                accent = Color.HSVToRGB(hue, Mathf.Clamp(saturation, .34f, .8f), Mathf.Clamp(value, .33f, .46f));
                break;
            }

            foreach (var label in window.GetComponentsInChildren<Text>())
            {
                if (!label.font) continue;
                font = label.font;
                break;
            }
        }
        if (!font) font = Resources.GetBuiltinResource<Font>("LegacyRuntime.ttf");
        return new ModTheme(panel, accent, font, states);
    }

    internal void StyleButton(Button button)
    {
        // Use native color transitions with reliable focus and disabled states for these flat controls.
        var colors = buttonColors;
        colors.normalColor = Color.white;
        colors.highlightedColor = Tint(colors.highlightedColor, .8f, 1f, 1f);
        colors.pressedColor = Tint(colors.pressedColor, .62f, .9f, 1f);
        colors.selectedColor = Tint(colors.selectedColor, .76f, .94f, 1f);
        colors.disabledColor = Tint(colors.disabledColor, .66f, .85f, .6f);
        colors.colorMultiplier = 1f;
        colors.fadeDuration = Mathf.Clamp(colors.fadeDuration, 0f, .2f);
        button.transition = Selectable.Transition.ColorTint;
        button.colors = colors;
    }

    static Color Opaque(Color color) => new Color(color.r, color.g, color.b, 1f);

    static Color Tint(Color native, float min, float max, float alpha)
    {
        return new Color(Mathf.Clamp(native.r, min, max), Mathf.Clamp(native.g, min, max),
            Mathf.Clamp(native.b, min, max), alpha);
    }
}

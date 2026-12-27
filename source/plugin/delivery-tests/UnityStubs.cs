using System;
using System.Text.Json;

namespace UnityEngine
{
    internal static class JsonUtility
    {
        private static readonly JsonSerializerOptions Options = new JsonSerializerOptions { IncludeFields = true };
        internal static string ToJson(object value) => JsonSerializer.Serialize(value, value.GetType(), Options);
        internal static T FromJson<T>(string value)
        {
            try { return JsonSerializer.Deserialize<T>(value, Options); }
            catch (JsonException error) { throw new ArgumentException("Invalid payload", error); }
        }
    }

    internal static class ImageConversion
    {
        internal static byte[] EncodeArrayToPNG(byte[] bytes, Experimental.Rendering.GraphicsFormat format,
            uint width, uint height, uint stride) => throw new NotSupportedException();
    }
}

namespace UnityEngine.Experimental.Rendering
{
    internal enum GraphicsFormat { R8G8B8A8_UNorm }
}

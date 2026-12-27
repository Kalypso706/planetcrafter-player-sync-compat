using System;
using System.Globalization;
using System.IO;
using System.Text;
using Newtonsoft.Json;

namespace PlanetCrafterPlayerSync
{
    internal static class SteamFriendProtocol
    {
        internal const int Channel = 0x5053;
        internal const int MaxWire = 64 * 1024;
        internal const int MaxBody = 180 * 1024;
        internal const int MaxRoster = 128;
        internal const uint Game = 1284190;

        // Unity serialization can omit nested mod-defined arrays. Use the same
        // explicit serializer for native roster entries, packets and decisions.
        internal static string Encode<T>(T request)
        {
            using var text = new StringWriter(CultureInfo.InvariantCulture);
            using var writer = new JsonTextWriter(text);
            JsonSerializer.Create().Serialize(writer, request);
            writer.Flush();
            return text.ToString();
        }

        internal static T Decode<T>(string value)
        {
            using var input = new StringReader(value);
            using var reader = new JsonTextReader(input) { MaxDepth = 12, DateParseHandling = DateParseHandling.None };
            return JsonSerializer.Create(new JsonSerializerSettings {
                CheckAdditionalContent = true, TypeNameHandling = TypeNameHandling.None
            }).Deserialize<T>(reader);
        }

        internal static string SteamId(ulong id) => id.ToString(CultureInfo.InvariantCulture);

        internal static bool TrySteamId(string text, out ulong id)
        {
            return ulong.TryParse(text, NumberStyles.None, CultureInfo.InvariantCulture, out id)
                && id != 0 && SteamId(id) == text;
        }

        internal static bool TryBytes(string data, out byte[] bytes)
        {
            bytes = null;
            if (string.IsNullOrEmpty(data) || data.Length > 4 * ((MaxWire + 2) / 3))
                return false;
            try
            {
                var decoded = Convert.FromBase64String(data);
                if (decoded.Length == 0 || decoded.Length > MaxWire)
                    return false;
                bytes = decoded;
                return true;
            }
            catch (FormatException) { return false; }
        }

        internal static string DisplayName(string name)
        {
            var safe = new StringBuilder();
            if (name != null)
            {
                for (int i = 0; i < name.Length && safe.Length < 64; i++)
                {
                    char c = name[i];
                    var category = char.GetUnicodeCategory(c);
                    if (char.IsHighSurrogate(c) && i + 1 < name.Length && char.IsLowSurrogate(name[i + 1]))
                    {
                        if (safe.Length < 63) safe.Append(c).Append(name[i + 1]);
                        i++;
                    }
                    else if (!char.IsSurrogate(c) && category != UnicodeCategory.Control &&
                             category != UnicodeCategory.Format && category != UnicodeCategory.ParagraphSeparator &&
                             category != UnicodeCategory.LineSeparator)
                        safe.Append(c);
                }
            }
            var result = safe.ToString().Trim();
            return result.Length == 0 ? "Steam friend" : result;
        }

        [Serializable] internal sealed class Friend
        {
            public string id;
            public string name;
            public bool playing;
        }

        [Serializable] internal sealed class Frame
        {
            public string id = "";
            public string peer;
            public string data;
        }

        [Serializable] internal sealed class Decision
        {
            public string invite;
            public string action;
            public bool live;
            public bool relay;
        }

        [Serializable] internal sealed class Request
        {
            public string session;
            public string self;
            public bool enabled;
            public Friend[] friends;
            public Frame[] rx;
            public string[] ack;
            public Decision decision;
        }

        [Serializable] internal sealed class Reply
        {
            public bool ok = false;
            public Frame[] tx = null;
            public Prompt prompt = null;
            public string note = "";
        }

        [Serializable] internal sealed class Prompt
        {
            public string invite = "";
            public string peer = "";
            public string name = "";
            public bool active = false;
            public bool outgoing = false;
            public bool live = false;
            public bool relay = false;
            public long expires = 0;
        }
    }
}

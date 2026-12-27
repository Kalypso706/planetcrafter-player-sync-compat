using System;
using System.IO;
using System.Security.Cryptography;
using System.Text;
using Newtonsoft.Json;
using Newtonsoft.Json.Linq;

namespace PlanetCrafterPlayerSync
{
    internal sealed class LiveModule
    {
        internal readonly int schema, revision;
        internal readonly long expires;
        internal readonly bool revoked;
        internal readonly string id, target, version, sha256, moduleSha256, entry, summary;
        private static readonly string[] Fields =
        {
            "schema", "id", "revision", "expires", "revoked", "target", "version", "sha256",
            "moduleSha256", "entry", "summary"
        };

        private LiveModule(JToken[] fields)
        {
            schema = fields[0].Value<int>();
            id = fields[1].Value<string>();
            revision = fields[2].Value<int>();
            expires = fields[3].Value<long>();
            revoked = fields[4].Value<bool>();
            target = fields[5].Value<string>();
            version = fields[6].Value<string>();
            sha256 = fields[7].Value<string>();
            moduleSha256 = fields[8].Value<string>();
            entry = fields[9].Value<string>();
            summary = fields[10].Value<string>();
        }

        internal bool Fresh(long utc) => utc > 0 && expires > utc;

        internal static LiveModule Parse(string payload)
        {
            var fields = LiveModuleVerifier.Fields(payload, Fields);
            for (int i = 0; i < fields.Length; i++)
            {
                var expected = i == 0 || i == 2 || i == 3 ? JTokenType.Integer :
                    i == 4 ? JTokenType.Boolean : JTokenType.String;
                if (fields[i].Type != expected) throw new InvalidDataException("Unsupported module field.");
            }
            var value = new LiveModule(fields);
            if (value.schema != 1 || value.revision <= 0 || value.expires <= 0 || !ValidID(value.id) ||
                !ValidPlugin(value.target, 128, extended: false) || !ValidPlugin(value.version, 64, extended: true) ||
                !Digest(value.sha256) || !Summary(value.summary) ||
                (value.revoked ? value.moduleSha256 != "" || value.entry != "" :
                    !Digest(value.moduleSha256) || !EntryPoint(value.entry)))
                throw new InvalidDataException("Unsupported module manifest.");
            return value;
        }

        private static bool Letter(char value) => value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z';
        private static bool Digit(char value) => value >= '0' && value <= '9';
        internal static bool ValidID(string value)
        {
            if (string.IsNullOrEmpty(value) || value.Length > 48 || value == "hud-power" ||
                value[0] < 'a' || value[0] > 'z')
                return false;
            foreach (char current in value)
                if ((current < 'a' || current > 'z') && !Digit(current) && current != '.' && current != '-')
                    return false;
            return true;
        }

        private static bool ValidPlugin(string value, int limit, bool extended)
        {
            if (string.IsNullOrEmpty(value) || value.Length > limit || !Letter(value[0]) && !Digit(value[0])) return false;
            foreach (char current in value)
                if (!Letter(current) && !Digit(current) && current != '.' && current != '-' && current != '_' &&
                    !(extended && current == '+')) return false;
            return true;
        }

        private static bool EntryPoint(string value)
        {
            if (string.IsNullOrEmpty(value) || value.Length > 160) return false;
            bool segmentStart = true, dotted = false;
            foreach (char current in value)
            {
                if (current == '.')
                {
                    if (segmentStart) return false;
                    dotted = segmentStart = true;
                    continue;
                }
                if (!Letter(current) && current != '_' && (segmentStart || !Digit(current))) return false;
                segmentStart = false;
            }
            return dotted && !segmentStart;
        }

        private static bool Digest(string value)
        {
            if (value?.Length != 64) return false;
            foreach (char current in value)
                if (!Digit(current) && (current < 'a' || current > 'f')) return false;
            return true;
        }

        private static bool Summary(string value)
        {
            if (string.IsNullOrEmpty(value) || value.Length > 160 || value.Trim() != value) return false;
            foreach (char current in value)
                if (current < 32 || current > 126 || current == '"' || current == '\\' ||
                    current == '<' || current == '>' || current == '&')
                    return false;
            return true;
        }
    }

    internal sealed class LiveModuleVerifier
    {
        internal const int MaxEnvelopeBytes = 8192;
        internal const int MaxDLLBytes = 512 * 1024;
        private const string KeyResource = "PlayerSync.ModuleKey.v1";
        private static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);
        private static readonly byte[] Domain = Utf8.GetBytes("planetcrafter-player-sync/live-module/v1\n");
        private readonly Func<RSAParameters> key;

        internal LiveModuleVerifier() : this(EmbeddedPin) { }
        internal LiveModuleVerifier(Func<RSAParameters> fixturePin) => key = fixturePin;

        internal LiveModule Verify(string wire, long utc, out string digest)
        {
            digest = null;
            byte[] envelope = Base64(wire, MaxEnvelopeBytes);
            var fields = Fields(Utf8.GetString(envelope), new[] { "payload", "signature" });
            if (fields[0].Type != JTokenType.String || fields[1].Type != JTokenType.String)
                throw new InvalidDataException("Malformed module signature envelope.");
            byte[] payload = Base64(fields[0].Value<string>(), MaxEnvelopeBytes);
            byte[] signature = Base64(fields[1].Value<string>(), 384);
            RSAParameters pin = key();
            if (pin.Modulus?.Length != 384 || pin.Exponent?.Length != 3 || pin.Exponent[0] != 1 ||
                pin.Exponent[1] != 0 || pin.Exponent[2] != 1 || signature.Length != 384)
                throw new InvalidDataException("No supported public pin for live modules.");
            var signed = new byte[Domain.Length + payload.Length];
            Buffer.BlockCopy(Domain, 0, signed, 0, Domain.Length);
            Buffer.BlockCopy(payload, 0, signed, Domain.Length, payload.Length);
            using (var rsa = RSA.Create())
            {
                rsa.ImportParameters(pin);
                if (!rsa.VerifyData(signed, signature, HashAlgorithmName.SHA256, RSASignaturePadding.Pkcs1))
                    throw new InvalidDataException("Live module signature did not verify.");
            }
            var manifest = LiveModule.Parse(Utf8.GetString(payload));
            if (!manifest.Fresh(utc)) throw new InvalidDataException("Live module manifest expired.");
            digest = Hash(payload);
            return manifest;
        }

        internal static string Hash(byte[] value)
        {
            using (var sha = SHA256.Create())
                return BitConverter.ToString(sha.ComputeHash(value)).Replace("-", "").ToLowerInvariant();
        }

        internal static JToken[] Fields(string json, string[] names)
        {
            using var text = new StringReader(json);
            using var reader = new JsonTextReader(text) { MaxDepth = 4, DateParseHandling = DateParseHandling.None };
            if (!reader.Read() || reader.TokenType != JsonToken.StartObject)
                throw new InvalidDataException("Malformed module document.");
            var fields = new JToken[names.Length];
            for (int i = 0; i < fields.Length; i++)
            {
                // Fixed key order also rejects duplicates, comments and
                // unknown keys. Only primitive values use the JSON reader.
                if (!reader.Read() || reader.TokenType != JsonToken.PropertyName ||
                    !string.Equals(reader.Value as string, names[i], StringComparison.Ordinal) ||
                    !reader.Read() || (reader.TokenType != JsonToken.String && reader.TokenType != JsonToken.Integer &&
                    reader.TokenType != JsonToken.Boolean))
                    throw new InvalidDataException("Malformed module document field.");
                fields[i] = new JValue(reader.Value);
            }
            if (!reader.Read() || reader.TokenType != JsonToken.EndObject || reader.Read())
                throw new InvalidDataException("Malformed module document end.");
            return fields;
        }

        private static byte[] Base64(string value, int maximum)
        {
            if (string.IsNullOrEmpty(value) || value.Length > 4 * ((maximum + 2) / 3))
                throw new InvalidDataException("Oversized module data.");
            var raw = Convert.FromBase64String(value);
            if (raw.Length > maximum || Convert.ToBase64String(raw) != value)
                throw new InvalidDataException("Invalid module encoding.");
            return raw;
        }

        private static RSAParameters EmbeddedPin()
        {
            using var stream = typeof(LiveModuleVerifier).Assembly.GetManifestResourceStream(KeyResource);
            if (stream == null) return default;
            if (stream.Length <= 0 || stream.Length > MaxEnvelopeBytes)
                throw new InvalidDataException("Live module public pin is outside bounds.");
            using var reader = new StreamReader(stream, Utf8);
            return ReadPin(reader.ReadToEnd());
        }

        internal static RSAParameters ReadPin(string json)
        {
            var fields = Fields(json, new[] { "der", "n", "e" });
            if (fields[0].Type != JTokenType.String || fields[1].Type != JTokenType.String || fields[2].Type != JTokenType.String)
                throw new InvalidDataException("Invalid live module public pin.");
            // RSAParameters works on the Unity Mono runtime and avoids
            // depending on a newer framework's SPKI import API.
            _ = Base64(fields[0].Value<string>(), 1024);
            return new RSAParameters { Modulus = Base64(fields[1].Value<string>(), 384), Exponent = Base64(fields[2].Value<string>(), 3) };
        }
    }
}

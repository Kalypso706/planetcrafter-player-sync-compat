using System;
using System.Globalization;
using System.IO;
using System.Security.Cryptography;
using System.Text;

namespace PlayerSync.Companion
{
    internal static class LeaseGuard
    {
        internal const string Version = "0.1.0";
        internal const string Original = "78c3777b5aed2bee0ee41e968d93d40f59b4d1077daf6f846e67a11fb1bc27bc";
        private const int MaxSize = 512;

        internal static bool TryRead(string path, string self, long now, out string reason)
        {
            if (!File.Exists(path))
            {
                reason = "lease absent";
                return false;
            }
            using (var stream = File.OpenRead(path))
            {
                var bytes = new byte[MaxSize + 1];
                int count = 0;
                while (count < bytes.Length)
                {
                    int read = stream.Read(bytes, count, bytes.Length - count);
                    if (read == 0)
                        break;
                    count += read;
                }
                if (count > MaxSize)
                {
                    reason = "lease too large";
                    return false;
                }
                return Validate(Encoding.UTF8.GetString(bytes, 0, count), self, now, out reason);
            }
        }

        internal static bool Validate(string text, string self, long now, out string reason)
        {
            var lines = text.Replace("\r\n", "\n").Split('\n');
            int count = lines.Length;
            if (count > 0 && lines[count - 1] == "")
                count--;
            if (count != 4 || lines[0] != Version || lines[1] != Original || !IsHash(self) || lines[2] != self)
            {
                reason = "lease identifier mismatch";
                return false;
            }
            if (!long.TryParse(lines[3], NumberStyles.None, CultureInfo.InvariantCulture, out var expires) ||
                expires <= now || expires - now > 90)
            {
                reason = "lease expired or invalid";
                return false;
            }
            reason = null;
            return true;
        }

        private static bool IsHash(string hash)
        {
            if (hash == null || hash.Length != 64)
                return false;
            foreach (char value in hash)
                if (!(value >= '0' && value <= '9') && !(value >= 'a' && value <= 'f'))
                    return false;
            return true;
        }

        internal static string Digest(Stream stream)
        {
            using (var sha = SHA256.Create())
                return BitConverter.ToString(sha.ComputeHash(stream)).Replace("-", "").ToLowerInvariant();
        }
    }
}

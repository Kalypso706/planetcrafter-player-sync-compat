using System;
using System.Collections.Generic;
using System.Text;

namespace PlanetCrafterPlayerSync
{
    // The desktop verifies signed catalogue bytes. The game still parses a
    // fresh program and checks the exact supported target before applying it.
    internal sealed class LiveRecipe
    {
        internal const string HudTarget = "sangbigye.planetcrafter.hudmetrics";
        internal const string HudVersion = "1.1.0";
        internal const string HudHash = "3ad96d4f9a35e6491c0757eb987e785c2dad2c87093154ef4a29386c01b0c5e7";

        public int schema;
        public string id;
        public int revision;
        public long expires;
        public bool revoked;
        public string target, version, sha256, hook, pattern, guard, output;

        private bool ValidHeader(long utc) =>
            utc > 0 && schema == 1 && id == "hud-power" && revision > 0 && expires > utc &&
            target == HudTarget && version == HudVersion && sha256 == HudHash && hook == "hud.power";

        internal bool Valid(long utc) =>
            revoked ? ValidHeader(utc) && pattern == "" && guard == "" && output == "" : Compile(utc) != null;

        internal LiveRecipeProgram Compile(long utc)
        {
            if (revoked || !ValidHeader(utc)) return null;
            bool addition, reverse;
            switch (guard)
            {
                case "0-1=2": addition = reverse = false; break;
                case "1-0=2": addition = false; reverse = true; break;
                case "0+1=2": addition = true; reverse = false; break;
                default: return null;
            }
            var input = LiveRecipeTemplate.Parse(pattern, input: true);
            var display = LiveRecipeTemplate.Parse(output, input: false);
            if (input == null || display == null) return null;
            return new LiveRecipeProgram(revision, expires, input, display, addition, reverse);
        }
    }

    internal sealed class LiveRecipeTemplate
    {
        internal const int MaximumLength = 80;
        private readonly string[] literals;
        private readonly int[] slots;

        private LiveRecipeTemplate(string[] literals, int[] slots)
        {
            this.literals = literals;
            this.slots = slots;
        }

        internal static LiveRecipeTemplate Parse(string value, bool input)
        {
            if (string.IsNullOrEmpty(value) || value.Length > MaximumLength) return null;
            var literals = new List<string>(5);
            var slots = new List<int>(4);
            int literal = 0, mask = 0;
            for (int i = 0; i < value.Length; i++)
            {
                if (value[i] != '{')
                {
                    if (!Literal(value[i], input)) return null;
                    continue;
                }
                if (i + 2 >= value.Length || value[i + 1] < '0' || value[i + 1] > '2' || value[i + 2] != '}' ||
                    slots.Count == 4 || input && slots.Count > 0 && i == literal)
                    return null;
                int slot = value[i + 1] - '0';
                if (input && (mask & (1 << slot)) != 0) return null;
                mask |= 1 << slot;
                literals.Add(value.Substring(literal, i - literal));
                slots.Add(slot);
                i += 2;
                literal = i + 1;
            }
            if (slots.Count == 0 || input && (slots.Count != 3 || mask != 7)) return null;
            literals.Add(value.Substring(literal));
            return new LiveRecipeTemplate(literals.ToArray(), slots.ToArray());
        }

        private static bool Literal(char value, bool input) =>
            value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' ||
            !input && value >= '0' && value <= '9' || " .,:/%()+-=".IndexOf(value) >= 0;

        internal bool Match(string value, out LiveRecipeNumbers numbers)
        {
            numbers = default;
            int cursor = 0;
            for (int i = 0; i < slots.Length; i++)
            {
                if (!TakeLiteral(value, literals[i], ref cursor) ||
                    !LiveRecipeNumber.Read(value, ref cursor, out var capture))
                    return false;
                numbers.Set(slots[i], capture);
            }
            return TakeLiteral(value, literals[slots.Length], ref cursor) && cursor == value.Length;
        }

        private static bool TakeLiteral(string value, string literal, ref int cursor)
        {
            if (value.Length - cursor < literal.Length ||
                string.CompareOrdinal(value, cursor, literal, 0, literal.Length) != 0)
                return false;
            cursor += literal.Length;
            return true;
        }

        internal string Render(string original, LiveRecipeNumbers numbers)
        {
            int length = literals[slots.Length].Length;
            for (int i = 0; i < slots.Length; i++)
                length += literals[i].Length + numbers.Get(slots[i]).Length;
            if (length > MaximumLength) return original;
            var result = new StringBuilder(length);
            for (int i = 0; i < slots.Length; i++)
            {
                var number = numbers.Get(slots[i]);
                result.Append(literals[i]).Append(original, number.Start, number.Length);
            }
            return result.Append(literals[slots.Length]).ToString();
        }
    }

    internal struct LiveRecipeNumbers
    {
        private LiveRecipeNumber first, second, third;

        internal LiveRecipeNumber Get(int index) => index == 0 ? first : index == 1 ? second : third;

        internal void Set(int index, LiveRecipeNumber value)
        {
            if (index == 0) first = value;
            else if (index == 1) second = value;
            else third = value;
        }
    }

    internal readonly struct LiveRecipeNumber
    {
        internal readonly long Value;
        internal readonly int Start, Length;

        private LiveRecipeNumber(long value, int start, int length)
        {
            Value = value;
            Start = start;
            Length = length;
        }

        internal static bool Read(string value, ref int cursor, out LiveRecipeNumber result)
        {
            result = default;
            int start = cursor;
            bool negative = cursor < value.Length && value[cursor] == '-';
            if (cursor < value.Length && (negative || value[cursor] == '+')) cursor++;
            int digits = cursor;
            ulong magnitude = 0;
            const ulong negativeLimit = 9223372036854775808UL;
            ulong limit = negative ? negativeLimit : long.MaxValue;
            while (cursor < value.Length && value[cursor] >= '0' && value[cursor] <= '9')
            {
                uint digit = (uint)(value[cursor++] - '0');
                if (magnitude > (limit - digit) / 10) return false;
                magnitude = 10 * magnitude + digit;
            }
            if (cursor == digits) return false;
            long parsed = negative ? magnitude == negativeLimit ? long.MinValue : -(long)magnitude : (long)magnitude;
            result = new LiveRecipeNumber(parsed, start, cursor - start);
            return true;
        }
    }

    // A compiled instance contains only bounded literals, slot indices and
    // one arithmetic check. It cannot dispatch another hook or call out.
    internal sealed class LiveRecipeProgram
    {
        internal int Revision { get; }
        internal long Expires { get; }
        private readonly LiveRecipeTemplate input, output;
        private readonly bool addition, reverse;

        internal LiveRecipeProgram(int revision, long expires, LiveRecipeTemplate input, LiveRecipeTemplate output,
            bool addition, bool reverse)
        {
            Revision = revision;
            Expires = expires;
            this.input = input;
            this.output = output;
            this.addition = addition;
            this.reverse = reverse;
        }

        internal bool Current(long utc) => utc > 0 && utc < Expires;

        internal string Format(string value)
        {
            if (string.IsNullOrEmpty(value) || value.Length > LiveRecipeTemplate.MaximumLength ||
                !input.Match(value, out var numbers))
                return value;
            long first = numbers.Get(reverse ? 1 : 0).Value;
            long second = numbers.Get(reverse ? 0 : 1).Value;
            long result;
            try { result = addition ? checked(first + second) : checked(first - second); }
            catch (OverflowException) { return value; }
            return result == numbers.Get(2).Value ? output.Render(value, numbers) : value;
        }
    }
}

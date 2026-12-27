using System;
using System.Text;

namespace PlanetCrafterPlayerSync
{
    internal static class SessionRuntimePolicy
    {
        internal enum Message : byte { Probe = 1, Proof, Result }

        private const byte WireVersion = 2;
        private const int HeaderSize = 22;
        internal const int MinBytes = HeaderSize;
        internal const int MaxBytes = HeaderSize + SessionPolicy.MaxPayloadBytes;
        internal const double PollSeconds = 20;
        internal const double TimeoutSeconds = 10;
        internal const double NoticeSeconds = 50;
        private const double MinProbeInterval = 5;
        internal static readonly byte[] NativeHeader = Encoding.ASCII.GetBytes("runtime|0");

        internal readonly struct Challenge
        {
            internal readonly Guid Scope;
            internal readonly uint Sequence;

            internal Challenge(Guid scope, uint sequence)
            {
                Scope = scope;
                Sequence = sequence;
            }

            internal bool Valid => Scope != Guid.Empty && Sequence != 0;

            internal bool Matches(Challenge other) => Scope == other.Scope && Sequence == other.Sequence;
        }

        internal static byte[] Encode(Message type, Challenge challenge, byte[] body)
        {
            var packet = new byte[HeaderSize + body.Length];
            packet[0] = WireVersion;
            packet[1] = (byte)type;
            Buffer.BlockCopy(challenge.Scope.ToByteArray(), 0, packet, 2, 16);
            for (int i = 0; i < 4; i++)
                packet[18 + i] = (byte)(challenge.Sequence >> (8 * i));
            Buffer.BlockCopy(body, 0, packet, HeaderSize, body.Length);
            return packet;
        }

        internal static bool ReadHeader(byte[] header, int bodyLength, out Message type, out Challenge challenge)
        {
            type = 0;
            challenge = default;
            if (header?.Length != HeaderSize || header[0] != WireVersion || bodyLength < 0 ||
                bodyLength > SessionPolicy.MaxPayloadBytes)
                return false;
            type = (Message)header[1];
            switch (type)
            {
                case Message.Probe when bodyLength == 0:
                case Message.Proof when bodyLength > NativeHeader.Length:
                case Message.Result when bodyLength <= SessionPolicy.MaxReasonBytes:
                    break;
                default:
                    return false;
            }
            var scope = new byte[16];
            Buffer.BlockCopy(header, 2, scope, 0, 16);
            uint sequence = (uint)header[18] | (uint)header[19] << 8 |
                (uint)header[20] << 16 | (uint)header[21] << 24;
            challenge = new Challenge(new Guid(scope), sequence);
            return challenge.Valid;
        }

        internal sealed class HostExchange
        {
            private readonly Guid scope = Guid.NewGuid();
            private uint lastSequence;
            private Challenge pending;
            private double deadline;
            internal double NextProbe;

            internal Challenge Begin(double now)
            {
                pending = new Challenge(scope, ++lastSequence);
                deadline = now + TimeoutSeconds;
                NextProbe = now + PollSeconds;
                return pending;
            }

            internal bool ExpectsProof(Challenge challenge, double now) =>
                pending.Valid && now < deadline && pending.Matches(challenge);

            internal bool AcceptProof(Challenge challenge, double now)
            {
                if (!ExpectsProof(challenge, now))
                    return false;
                Cancel();
                return true;
            }

            internal bool Expire(double now)
            {
                if (!pending.Valid || now < deadline)
                    return false;
                Cancel();
                return true;
            }

            internal void Cancel() => pending = default;
        }

        internal sealed class GuestExchange
        {
            private Challenge last;
            private bool awaitingResult;
            private double opened;

            internal bool AcceptProbe(Challenge challenge, double now)
            {
                if (!challenge.Valid || last.Valid &&
                    (last.Scope != challenge.Scope || last.Sequence >= challenge.Sequence || now - opened < MinProbeInterval))
                    return false;
                last = challenge;
                opened = now;
                awaitingResult = true;
                return true;
            }

            internal bool ExpectsResult(Challenge challenge, double now) =>
                awaitingResult && now - opened < TimeoutSeconds && last.Matches(challenge);

            internal bool AcceptResult(Challenge challenge, double now)
            {
                if (!ExpectsResult(challenge, now))
                    return false;
                awaitingResult = false;
                return true;
            }
        }
    }
}

using System;
using System.Diagnostics;
using System.Threading;

namespace PlanetCrafterPlayerSync
{
    [Flags]
    internal enum GameplayFamily
    {
        None = 0,
        Build = 1,
        InventoryLink = 2,
        InventoryMutation = 4,
        AddOrRemoveRpc = 8,
        AddNewRpc = 16,
        RetrieveRpc = 32,
        Logistics = 64,
        Drone = 128,
        AutoCraft = 256,
        Prefetch = 512,
        Movement = 1024,
        Ground = 2048,
        Scene = 4096,
        Lifecycle = 8192
    }

    internal readonly struct GameplaySample : IEquatable<GameplaySample>
    {
        internal readonly int Coverage, Recent, Immediate, Loading;

        internal GameplaySample(int coverage, int recent, int immediate, int loading)
        {
            Coverage = coverage;
            Recent = recent;
            Immediate = immediate;
            Loading = loading;
        }

        public bool Equals(GameplaySample other) => Coverage == other.Coverage && Recent == other.Recent &&
            Immediate == other.Immediate && Loading == other.Loading;
        public override bool Equals(object obj) => obj is GameplaySample other && Equals(other);
        public override int GetHashCode() => ((Coverage * 397 ^ Recent) * 397 ^ Immediate) * 397 ^ Loading;
        public static bool operator ==(GameplaySample left, GameplaySample right) => left.Equals(right);
        public static bool operator !=(GameplaySample left, GameplaySample right) => !left.Equals(right);
    }

    internal static class GameplayActivity
    {
        private static readonly GameplayActivityWindow Window = new GameplayActivityWindow(Stopwatch.Frequency);

        internal static bool Active => Window.Active;
        internal static long ConsentVersion => Window.ConsentVersion;
        internal static string Status => Window.Status;
        internal static void SetConsent(object token) => Window.SetConsent(token);
        internal static GameplaySample Capture(object token) => Window.Capture(token, Stopwatch.GetTimestamp());

        internal static void Hooks(GameplayFamily installed, GameplayFamily unavailable) =>
            Window.Hooks(installed, unavailable);
        internal static void Drop() => Window.Drop();
        internal static void Enter(GameplayFamily family) => Window.Enter(family, Stopwatch.GetTimestamp());
        internal static void World(bool scopeChanged, bool loadingKnown, bool loading,
            bool movementKnown, bool moved) => Window.World(scopeChanged, loadingKnown, loading,
                movementKnown, moved, Stopwatch.GetTimestamp());
        internal static void EndWorld() => Window.EndWorld();
        internal static void StopMovement() => Window.StopMovement();
    }

    // One Unity-thread writer, bounded readers on BepInEx logger threads.
    // A failed optimistic read returns unavailable evidence. Readers never
    // retain a partial write or wait for Unity to finish sampling.
    internal sealed class GameplayActivityWindow
    {
        private const int FamilyCount = 14;
        private const int FamilyMask = (1 << FamilyCount) - 1;
        private const long CounterLimit = 1000000000000;
        private const long Unset = -1;
        private readonly long[] entered = new long[FamilyCount];
        private readonly long recentTicks, immediateTicks;
        private object consent;
        private long publication, consentVersion, worldAt = Unset, lastTransition = Unset, lastMovement = Unset;
        private long dropped, stale, contested, uncovered, resets;
        private long movements, loadTransitions, admittedEntries;
        private int installed, unavailable, worldCoverage, loadingCode;

        internal GameplayActivityWindow(long frequency)
        {
            if (frequency <= 0 || frequency > long.MaxValue / 3)
                throw new ArgumentOutOfRangeException(nameof(frequency));
            recentTicks = frequency * 3;
            immediateTicks = frequency / 2;
            ClearEntries();
        }

        internal bool Active => Volatile.Read(ref consent) != null;
        internal long ConsentVersion => Interlocked.Read(ref consentVersion);
        internal string Status =>
            $"activityCoverage={(Volatile.Read(ref installed) | Volatile.Read(ref worldCoverage)):x} " +
            $"activityUnavailable={Volatile.Read(ref unavailable):x} activityMissing={Interlocked.Read(ref uncovered)} " +
            $"activityStale={Interlocked.Read(ref stale)} activityDropped={Interlocked.Read(ref dropped)} " +
            $"activityContested={Interlocked.Read(ref contested)} activityResets={Interlocked.Read(ref resets)} " +
            $"activityMovement={Interlocked.Read(ref movements)} activityLoadTransitions={Interlocked.Read(ref loadTransitions)} " +
            $"activityEntries={Interlocked.Read(ref admittedEntries)}";

        internal void SetConsent(object token)
        {
            if (ReferenceEquals(Volatile.Read(ref consent), token)) return;
            BeginWrite();
            ClearWorld();
            Interlocked.Increment(ref consentVersion);
            Volatile.Write(ref consent, token);
            EndWrite();
        }

        internal void Hooks(GameplayFamily ready, GameplayFamily missing)
        {
            int next = (int)ready & FamilyMask;
            int nextUnavailable = (int)missing & FamilyMask;
            if (next == installed && nextUnavailable == unavailable) return;
            BeginWrite();
            int lostCoverage = installed & ~next;
            installed = next;
            unavailable = nextUnavailable;
            ClearFamilies(lostCoverage);
            EndWrite();
        }

        internal void World(bool scopeChanged, bool loadingKnown, bool loading, bool movementKnown, bool moved, long now)
        {
            if (!Active) return;
            BeginWrite();
            if (scopeChanged) ClearWorld();
            worldAt = now;
            worldCoverage = (loadingKnown ? (int)GameplayFamily.Scene : 0) |
                (movementKnown ? (int)GameplayFamily.Movement : 0);
            if (loadingKnown)
            {
                int nextLoading = loading ? 2 : 1;
                if (loadingCode != 0 && loadingCode != nextLoading)
                {
                    lastTransition = now;
                    IncrementLocal(ref loadTransitions);
                }
                loadingCode = nextLoading;
            }
            else
            {
                loadingCode = 0;
                lastTransition = Unset;
            }
            if (!movementKnown) lastMovement = Unset;
            else if (moved)
            {
                lastMovement = now;
                IncrementLocal(ref movements);
            }
            EndWrite();
        }

        internal void EndWorld()
        {
            if (!Active || worldAt == Unset) return;
            BeginWrite();
            ClearWorld();
            EndWrite();
        }

        internal void StopMovement()
        {
            const int movement = (int)GameplayFamily.Movement;
            if ((worldCoverage & movement) == 0) return;
            BeginWrite();
            worldCoverage &= ~movement;
            lastMovement = Unset;
            EndWrite();
        }

        internal void Drop()
        {
            if (Active) Interlocked.Increment(ref dropped);
        }

        internal void Enter(GameplayFamily family, long now)
        {
            if (!Active || family == GameplayFamily.None) return;
            int accepted = (int)family & installed;
            if (worldAt == Unset || accepted == 0)
            {
                Interlocked.Increment(ref dropped);
                return;
            }
            BeginWrite();
            Mark(accepted, now);
            IncrementLocal(ref admittedEntries);
            EndWrite();
        }

        internal GameplaySample Capture(object token, long now)
        {
            if (token == null) return default;
            for (int attempt = 0; attempt < 2; attempt++)
            {
                long version = Volatile.Read(ref publication);
                if ((version & 1) != 0) continue;
                if (!ReferenceEquals(Volatile.Read(ref consent), token))
                {
                    Interlocked.Increment(ref stale);
                    return default;
                }

                long observed = Interlocked.Read(ref worldAt);
                bool fresh = Within(now, observed, recentTicks);
                int worldSources = Volatile.Read(ref worldCoverage);
                int coverage = fresh ? Volatile.Read(ref installed) | worldSources : 0;
                long transition = Interlocked.Read(ref lastTransition);
                long movement = Interlocked.Read(ref lastMovement);
                int recent = 0, immediate = 0;
                for (int i = 0; i < entered.Length; i++)
                {
                    int bit = 1 << i;
                    if ((coverage & bit) == 0) continue;
                    long stamp = Interlocked.Read(ref entered[i]);
                    if ((worldSources & bit) != 0)
                    {
                        if (bit == (int)GameplayFamily.Scene) stamp = Math.Max(stamp, transition);
                        else if (bit == (int)GameplayFamily.Movement) stamp = Math.Max(stamp, movement);
                    }
                    if (Within(now, stamp, recentTicks))
                    {
                        recent |= bit;
                        if (Within(now, stamp, immediateTicks)) immediate |= bit;
                    }
                }
                int loading = fresh ? Volatile.Read(ref loadingCode) : 0;
                if (loading == 1 && Within(now, transition, recentTicks))
                    loading = 3;
                if (Interlocked.Read(ref publication) != version) continue;

                if (!fresh && observed != Unset) Interlocked.Increment(ref stale);
                if (coverage != FamilyMask) Interlocked.Increment(ref uncovered);
                return new GameplaySample(coverage, recent, immediate, loading);
            }
            Interlocked.Increment(ref contested);
            return default;
        }

        private static bool Within(long now, long stamp, long length) => stamp >= 0 && now >= stamp && now - stamp <= length;
        private static void IncrementLocal(ref long counter)
        {
            if (counter < CounterLimit) Interlocked.Increment(ref counter);
        }

        private void BeginWrite() => Interlocked.Increment(ref publication);
        private void EndWrite() => Interlocked.Increment(ref publication);

        private void ClearWorld()
        {
            worldAt = lastTransition = lastMovement = Unset;
            worldCoverage = loadingCode = 0;
            ClearEntries();
            Interlocked.Increment(ref resets);
        }

        private void ClearEntries() => ClearFamilies(FamilyMask);

        private void ClearFamilies(int mask)
        {
            if (mask == 0) return;
            for (int i = 0; i < entered.Length; i++)
                if ((mask & (1 << i)) != 0)
                    entered[i] = Unset;
        }

        private void Mark(int mask, long now)
        {
            for (int i = 0; i < entered.Length; i++)
                if ((mask & (1 << i)) != 0)
                    entered[i] = now;
        }
    }
}

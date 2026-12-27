using System;
using System.Collections.Generic;
using System.Linq;
using System.Reflection;
using System.Reflection.Emit;
using HarmonyLib;
using Steamworks;
using Unity.Netcode;
using UnityEngine;

namespace PlanetCrafterPlayerSync
{
    internal sealed class SteamTransportOrdering : IDisposable
    {
        private static SteamTransportOrdering active;
        private readonly Harmony harmony = new Harmony("local.planetcrafter.playersync.steam-transport-ordering");
        private readonly EarlySteamConnections<HSteamNetConnection> pending = new EarlySteamConnections<HSteamNetConnection>();
        private readonly SessionTransportLedger ledger;
        private NetworkTransport owner;
        private int deferredPolls;
        private bool patched, shapeVerified;

        internal SteamTransportOrdering(SessionTransportLedger ledger)
        {
            this.ledger = ledger;
            if (active != null)
                return;
            active = this;
            try
            {
                Type transport = AccessTools.TypeByName("Netcode.Transports.SteamNetworkingSocketsTransport");
                if (transport != null && typeof(NetworkTransport).IsAssignableFrom(transport))
                {
                    MethodInfo poll = AccessTools.DeclaredMethod(transport, nameof(NetworkTransport.PollEvent),
                        new[] { typeof(ulong).MakeByRefType(), typeof(ArraySegment<byte>).MakeByRefType(), typeof(float).MakeByRefType() });
                    MethodInfo shutdown = AccessTools.DeclaredMethod(transport, nameof(NetworkTransport.Shutdown), Type.EmptyTypes);
                    if (poll?.ReturnType == typeof(NetworkEvent) && shutdown?.ReturnType == typeof(void))
                    {
                        harmony.Patch(poll, transpiler: Hook(nameof(DeferEarlyReads)));
                        if (shapeVerified)
                        {
                            harmony.Patch(shutdown, prefix: Hook(nameof(BeforeShutdown)));
                            patched = true;
                        }
                    }
                }
            }
            catch (Exception)
            {
                // Keep the game's transport and compatibility hooks available.
            }
            if (!patched)
            {
                active = null;
                harmony.UnpatchSelf();
            }
            ledger.Add(SessionTransportEvent.SteamOrdering, patched ? 1 : 0);
        }

        private static HarmonyMethod Hook(string name) => new HarmonyMethod(
            AccessTools.DeclaredMethod(typeof(SteamTransportOrdering), name));

        private static IEnumerable<CodeInstruction> DeferEarlyReads(IEnumerable<CodeInstruction> instructions)
        {
            var code = instructions.ToList();
            var accept = AccessTools.DeclaredMethod(typeof(SteamNetworkingSockets), nameof(SteamNetworkingSockets.AcceptConnection),
                new[] { typeof(HSteamNetConnection) });
            var receive = AccessTools.DeclaredMethod(typeof(SteamNetworkingSockets), nameof(SteamNetworkingSockets.ReceiveMessagesOnConnection),
                new[] { typeof(HSteamNetConnection), typeof(IntPtr[]), typeof(int) });
            var dequeue = AccessTools.DeclaredMethod(typeof(Queue<SteamNetConnectionStatusChangedCallback_t>), "Dequeue", Type.EmptyTypes);
            var acceptCalls = code.Where(instruction => accept != null && instruction.Calls(accept)).ToArray();
            var receiveCalls = code.Where(instruction => receive != null && instruction.Calls(receive)).ToArray();
            var dequeueCalls = code.Where(instruction => dequeue != null && instruction.Calls(dequeue)).ToArray();
            if (acceptCalls.Length != 1 || receiveCalls.Length != 1 || dequeueCalls.Length != 1 ||
                acceptCalls[0].blocks.Count != 0 || receiveCalls[0].blocks.Count != 0 || dequeueCalls[0].blocks.Count != 0 ||
                code.IndexOf(dequeueCalls[0]) >= code.IndexOf(acceptCalls[0]) || code.IndexOf(acceptCalls[0]) >= code.IndexOf(receiveCalls[0]))
                return code;

            ReplaceCall(code, acceptCalls[0], nameof(Accept));
            ReplaceCall(code, receiveCalls[0], nameof(Receive));
            ReplaceCall(code, dequeueCalls[0], nameof(Dequeue));
            if (active != null)
                active.shapeVerified = true;
            return code;
        }

        private static void ReplaceCall(List<CodeInstruction> code, CodeInstruction call, string name)
        {
            var instance = new CodeInstruction(OpCodes.Ldarg_0);
            instance.labels.AddRange(call.labels);
            call.labels.Clear();
            code.Insert(code.IndexOf(call), instance);
            call.opcode = OpCodes.Call;
            call.operand = AccessTools.DeclaredMethod(typeof(SteamTransportOrdering), name);
        }

        private static EResult Accept(HSteamNetConnection socket, NetworkTransport transport)
        {
            EResult result = SteamNetworkingSockets.AcceptConnection(socket);
            var ordering = active;
            if (result == EResult.k_EResultOK && ordering != null)
            {
                if (!ReferenceEquals(ordering.owner, transport))
                {
                    ordering.Reset();
                    ordering.owner = transport;
                }
                bool tracked = ordering.pending.Add(socket, Time.realtimeSinceStartup);
                ordering.ledger.Add(SessionTransportEvent.SteamOrderingAccepted, tracked ? 1 : 0);
            }
            return result;
        }

        private static int Receive(HSteamNetConnection socket, IntPtr[] messages, int maxMessages, NetworkTransport transport)
        {
            var ordering = active;
            if (ordering != null && ReferenceEquals(ordering.owner, transport))
            {
                if (ordering.pending.ShouldDefer(socket, Time.realtimeSinceStartup, out bool expired))
                {
                    if (ordering.deferredPolls < int.MaxValue)
                        ordering.deferredPolls++;
                    return 0;
                }
                if (expired)
                    ordering.ledger.Add(SessionTransportEvent.SteamOrderingExpired, ordering.deferredPolls);
            }
            return SteamNetworkingSockets.ReceiveMessagesOnConnection(socket, messages, maxMessages);
        }

        private static SteamNetConnectionStatusChangedCallback_t Dequeue(
            Queue<SteamNetConnectionStatusChangedCallback_t> queue, NetworkTransport transport)
        {
            var status = queue.Dequeue();
            var ordering = active;
            if (ordering == null || !ReferenceEquals(ordering.owner, transport))
                return status;
            var state = status.m_info.m_eState;
            // The original PollEvent returns Connect/Disconnect on these states
            // before polling any data. Leave the callback unmodified.
            if ((state == ESteamNetworkingConnectionState.k_ESteamNetworkingConnectionState_Connected ||
                state == ESteamNetworkingConnectionState.k_ESteamNetworkingConnectionState_ClosedByPeer ||
                state == ESteamNetworkingConnectionState.k_ESteamNetworkingConnectionState_ProblemDetectedLocally) &&
                ordering.pending.Complete(status.m_hConn))
                ordering.ledger.Add(SessionTransportEvent.SteamOrderingReleased, (int)state, ordering.deferredPolls);
            return status;
        }

        private static void BeforeShutdown(NetworkTransport __instance)
        {
            var ordering = active;
            if (ordering != null && ReferenceEquals(ordering.owner, __instance))
                ordering.Reset();
        }

        internal void Reset()
        {
            int count = pending.Reset();
            if (count != 0)
                ledger.Add(SessionTransportEvent.SteamOrderingReset, count, deferredPolls);
            owner = null;
        }

        public void Dispose()
        {
            Reset();
            if (active == this)
                active = null;
            if (patched)
                harmony.UnpatchSelf();
        }
    }
}

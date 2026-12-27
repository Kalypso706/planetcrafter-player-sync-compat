using System;
using System.Collections.Generic;
using System.Reflection;
using System.Reflection.Emit;
using BepInEx.Configuration;
using UnityEngine;

namespace BepInEx
{
    public sealed class BepInPlugin : Attribute
    {
        public BepInPlugin(string id, string name, string version) {}
    }
    public sealed class BepInDependency : Attribute
    {
        public BepInDependency(string id) {}
    }
    public class BaseUnityPlugin : UnityEngine.Object
    {
        public ConfigFile Config = new();
        public Logging.ManualLogSource Logger = new();
    }
}

namespace BepInEx.Configuration
{
    public sealed class ConfigEntry<T> { public T Value; }
    public sealed class ConfigFile
    {
        public object Entry;
        public bool TryGetEntry<T>(string section, string key, out ConfigEntry<T> entry)
        {
            entry = Entry as ConfigEntry<T>;
            return entry != null;
        }
    }
}

namespace BepInEx.Logging
{
    public sealed class ManualLogSource
    {
        public readonly List<string> Messages = new();
        public void LogInfo(string message) => Messages.Add(message);
        public void LogWarning(string message) => Messages.Add(message);
    }
}

namespace BepInEx.Bootstrap
{
    public sealed class PluginInfo
    {
        public BepInEx.BaseUnityPlugin Instance;
        public Version Version = new("2.0.7");
        public PluginInfo Metadata => this;
    }
    public static class Chainloader
    {
        public static Dictionary<string, PluginInfo> PluginInfos = new();
    }
}

namespace HarmonyLib
{
    public sealed class HarmonyMethod
    {
        public MethodInfo Target;
        public HarmonyMethod(Type type, string method) { Target = type.GetMethod(method); }
    }
    public sealed class CodeInstruction
    {
        public OpCode opcode;
        public object operand;
        public List<int> labels = new();
        public CodeInstruction(OpCode opcode, object operand) { this.opcode = opcode; this.operand = operand; }
    }
    public static class AccessTools
    {
        private const BindingFlags Declared = BindingFlags.Public | BindingFlags.NonPublic |
            BindingFlags.Static | BindingFlags.Instance | BindingFlags.DeclaredOnly;
        public static MethodInfo DeclaredMethod(Type type, string name, Type[] parameters = null) =>
            parameters == null ? type.GetMethod(name, Declared) : type.GetMethod(name, Declared, null, parameters, null);
        public static FieldInfo DeclaredField(Type type, string name) => type.GetField(name, Declared);
    }
    public sealed class Harmony
    {
        public static int Installed;
        public Harmony(string id) {}
        public void Patch(MethodInfo target, HarmonyMethod transpiler)
        {
            Installed++;
            var code = new[] {
                new CodeInstruction(OpCodes.Callvirt, typeof(SpaceCraft.WorldObject).GetMethod("GetLinkedInventoryId")),
                new CodeInstruction(OpCodes.Callvirt, typeof(SpaceCraft.WorldObject).GetMethod("GetPosition"))
            };
            transpiler.Target.Invoke(null, new object[] { code });
        }
        public void UnpatchSelf() => Installed--;
    }
}

namespace UnityEngine
{
    public class Object
    {
        public bool Destroyed;
        public static implicit operator bool(Object value) => value != null && !value.Destroyed;
    }
    public readonly record struct Vector3(float x, float y, float z);
    public sealed class Transform { public Vector3 position; }
    public sealed class GameObject : Object
    {
        public bool activeInHierarchy = true;
        public object Component;
        public T GetComponent<T>() where T : class => Component as T;
    }
    public static class Time { public static float unscaledTime; }
}

namespace Unity.Netcode
{
    public class NetworkManager : UnityEngine.Object
    {
        public static NetworkManager Singleton;
        public bool IsListening = true;
        public bool IsConnectedClient = true;
        public bool IsClient = true;
        public bool IsServer;
    }
}

namespace SpaceCraft
{
    public sealed class Group
    {
        public string Id;
        public string GetId() => Id;
    }
    public sealed class Inventory
    {
        public int Id;
        public int GetId() => Id;
    }
    public sealed class WorldObject
    {
        public GameObject SceneObject;
        public Group Group;
        public int Link;
        public Vector3 StoredPosition;
        public GameObject GetGameObject() => SceneObject;
        public Group GetGroup() => Group;
        public int GetLinkedInventoryId() => Link;
        public Vector3 GetPosition() => StoredPosition;
    }
    public sealed class InventoryAssociatedProxy : UnityEngine.Object
    {
        private WorldObject _worldObject;
        private int _inventoryId;
        public void Confirm(WorldObject chest, int inventoryId)
        {
            _worldObject = chest;
            _inventoryId = inventoryId;
        }
        public bool IsSpawned = true;
        public bool IsClient = true;
        public bool IsServer;
        public bool isActiveAndEnabled = true;
        public int SecondaryIndex = -1;
        public int GetSecondaryInventoryIndex() => SecondaryIndex;
        public Transform transform = new();
    }
    public sealed class InventoriesHandler : UnityEngine.Object
    {
        public static InventoriesHandler Instance;
        public readonly Dictionary<int, Inventory> Cached = new();
        public Inventory GetInventoryById(int id) => Cached.GetValueOrDefault(id);
    }
}

namespace PlanetCrafterInventoryStacking
{
    public static class InventoryPatches
    {
        private static List<(SpaceCraft.Inventory, SpaceCraft.WorldObject)> FindNearbyItemsForMissing(
            Dictionary<SpaceCraft.Group, int> missing, Vector3 position, float radius, SpaceCraft.Inventory playerInventory) =>
            throw new InvalidOperationException("Lookup stub should never be invoked.");
    }
}

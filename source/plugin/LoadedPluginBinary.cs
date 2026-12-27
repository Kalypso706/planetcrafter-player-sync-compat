using System;
using System.IO;
using System.Security.Cryptography;
using Mono.Cecil;

namespace PlanetCrafterPlayerSync
{
    internal sealed class LoadedPluginBinary
    {
        internal const int MaxAssemblyBytes = 128 * 1024 * 1024;
        internal readonly Guid Module;
        internal readonly string AssemblyName, Hash;

        private LoadedPluginBinary(Guid module, string assemblyName, string hash)
        {
            Module = module;
            AssemblyName = assemblyName;
            Hash = hash;
        }

        internal bool Matches(Guid module, string assemblyName) => Module == module && AssemblyName == assemblyName;

        internal static LoadedPluginBinary Verify(string path, Guid module, string assemblyName,
            LoadedPluginBinary previous, bool fullScan, SHA256 sha, ref string stage)
        {
            // Vortex can deploy a symbolic link to another drive. The opened
            // stream describes the assembly bytes, even when FileInfo describes the link.
            stage = "open";
            using (var stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read))
            {
                stage = "size";
                long length = stream.CanSeek ? stream.Length : 0;
                if (length <= 0 || length > MaxAssemblyBytes)
                    throw new InvalidDataException("Plugin DLL is outside the supported size.");

                stage = "read";
                var bytes = new byte[(int)length];
                int offset = 0;
                while (offset < bytes.Length)
                {
                    int count = stream.Read(bytes, offset, bytes.Length - offset);
                    if (count == 0)
                        throw new EndOfStreamException("Plugin DLL ended during verification.");
                    offset += count;
                }
                if (stream.ReadByte() != -1 || stream.Length != length)
                    throw new InvalidDataException("Plugin DLL length changed during verification.");

                stage = "hash";
                string digest = BitConverter.ToString(sha.ComputeHash(bytes)).Replace("-", "").ToLowerInvariant();
                if (previous != null && previous.Matches(module, assemblyName))
                {
                    stage = "changed";
                    if (previous.Hash != digest)
                        throw new InvalidDataException("Plugin DLL changed since it was verified.");
                    if (!fullScan) return previous;
                }

                stage = "identity";
                // Verify the identity from the same snapshot that produced the hash.
                // Cecil reads assembly metadata without loading the DLL into the game.
                using (var snapshot = new MemoryStream(bytes, false))
                using (var assembly = AssemblyDefinition.ReadAssembly(snapshot, new ReaderParameters { InMemory = true }))
                    if (assembly.MainModule.Mvid != module || assembly.Name.Name != assemblyName)
                        throw new InvalidDataException("Plugin DLL does not match the loaded assembly.");
                return new LoadedPluginBinary(module, assemblyName, digest);
            }
        }
    }
}

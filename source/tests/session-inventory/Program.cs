using System;
using System.IO;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using PlanetCrafterPlayerSync;

internal static class Program
{
    private static string Stage;
    private static int Passed;
    private static readonly Guid Module = typeof(Program).Module.ModuleVersionId;
    private static readonly string Name = typeof(Program).Assembly.GetName().Name;

    private static int Main(string[] args)
    {
        if (args.Length > 1) throw new ArgumentException("Specify at most one deployment drive or directory.");
        string staging = Directory.CreateTempSubdirectory("playersync-inventory-").FullName;
        string deployment = args.Length == 0 ? staging :
            Directory.CreateDirectory(Path.Combine(args[0], "playersync-inventory-" + Guid.NewGuid().ToString("N"))).FullName;
        try
        {
            string original = Path.Combine(staging, "original.dll");
            File.Copy(typeof(Program).Assembly.Location, original);
            var verified = Verify(original);
            Check("regular DLL", verified.Hash == Convert.ToHexString(SHA256.HashData(File.ReadAllBytes(original))).ToLowerInvariant());
            Check("repeat scan reuses verified identity", ReferenceEquals(verified, Verify(original, verified)));
            Check("forced scan checks identity again", !ReferenceEquals(verified, Verify(original, verified, true)));

            string hardlink = Path.Combine(staging, "hardlink.dll");
            CreateHardLink(hardlink, original);
            Check("hard-linked DLL", Verify(hardlink).Hash == verified.Hash);

            string deployed = Path.Combine(deployment, "deployed.dll");
            File.CreateSymbolicLink(deployed, original);
            Check("symbolic link DLL", Verify(deployed).Hash == verified.Hash);
            string empty = Path.Combine(staging, "empty.dll");
            File.WriteAllBytes(empty, Array.Empty<byte>());
            ExpectFailure("empty DLL", "size", () => Verify(empty));
            string oversized = Path.Combine(staging, "oversized.dll");
            using (var file = File.Create(oversized)) file.SetLength((long)LoadedPluginBinary.MaxAssemblyBytes + 1);
            ExpectFailure("oversized DLL", "size", () => Verify(oversized));
            ExpectFailure("wrong assembly MVID", "identity", () => Verify(deployed, module: Guid.Empty));
            ExpectFailure("wrong assembly name", "identity", () => Verify(deployed, assemblyName: "DifferentAssembly"));

            string changed = Path.Combine(staging, "changed.dll");
            File.Copy(original, changed);
            using (var file = File.Open(changed, FileMode.Append)) file.WriteByte(0x50);
            Check("changed bytes retain assembly identity", Verify(changed).Hash != verified.Hash);
            File.Delete(deployed);
            File.CreateSymbolicLink(deployed, changed);
            ExpectFailure("link repointed to changed bytes with same identity", "changed", () => Verify(deployed, verified));

            File.Delete(deployed);
            File.CreateSymbolicLink(deployed, Path.Combine(staging, "missing.dll"));
            ExpectFailure("broken symbolic link", "open", () => Verify(deployed, verified));
            File.Delete(deployed);
            File.CreateSymbolicLink(deployed, changed);
            ExpectFailure("reject changed bytes after failed open", "changed", () => Verify(deployed, verified));
            File.Delete(deployed);
            File.CreateSymbolicLink(deployed, original);
            Check("original bytes verify after link restored", Verify(deployed, verified).Hash == verified.Hash);

            Console.WriteLine($"{Passed} inventory verification checks passed.");
            return 0;
        }
        finally
        {
            if (staging != deployment) Directory.Delete(deployment, recursive: true);
            Directory.Delete(staging, recursive: true);
        }
    }

    private static LoadedPluginBinary Verify(string path, LoadedPluginBinary previous = null, bool fullScan = false,
        Guid? module = null, string assemblyName = null)
    {
        Stage = "not-started";
        using var sha = SHA256.Create();
        return LoadedPluginBinary.Verify(path, module ?? Module, assemblyName ?? Name, previous, fullScan, sha, ref Stage);
    }

    private static void ExpectFailure(string name, string stage, Action verify)
    {
        try { verify(); }
        catch (Exception error) when (error is IOException or InvalidDataException)
        {
            Check(name + $" at {stage}", Stage == stage);
            return;
        }
        throw new Exception(name + " was unexpectedly accepted.");
    }

    private static void Check(string name, bool passed)
    {
        if (!passed) throw new Exception("Failed: " + name);
        Passed++;
        Console.WriteLine("PASS " + name);
    }

    private static void CreateHardLink(string path, string target)
    {
        bool created = OperatingSystem.IsWindows() ? CreateHardLinkWindows(path, target, IntPtr.Zero) : LinkUnix(target, path) == 0;
        if (!created) throw new IOException($"Could not create hard link ({Marshal.GetLastWin32Error()}).");
    }

    [DllImport("kernel32.dll", EntryPoint = "CreateHardLinkW", CharSet = CharSet.Unicode, SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static extern bool CreateHardLinkWindows(string path, string target, IntPtr reserved);

    [DllImport("libc", EntryPoint = "link", SetLastError = true)]
    private static extern int LinkUnix(string target, string path);
}

using System;
using System.IO;
using System.Linq;
using System.Collections.Generic;
using System.Web.Script.Serialization;
using Mono.Cecil;

// Read CLI metadata only. Never load plugin assemblies or run their constructors.
static class ReadPlugins {
    static int Main() {
        var results = new List<object>();
        string file;
        while ((file = Console.ReadLine()) != null) {
            using (var assembly = AssemblyDefinition.ReadAssembly(file)) {
                foreach (var type in assembly.MainModule.GetTypes()) {
                    var attrs = type.CustomAttributes;
                    var plug = attrs.FirstOrDefault(x => x.AttributeType.FullName == "BepInEx.BepInPlugin");
                    if (plug == null) continue;
                    var requires = new Dictionary<string,string>(StringComparer.OrdinalIgnoreCase);
                    var conflicts = new List<string>();
                    foreach (var attr in attrs) {
                        var kind = attr.AttributeType.FullName;
                        if (kind == "BepInEx.BepInIncompatibility") conflicts.Add((string)attr.ConstructorArguments[0].Value);
                        if (kind != "BepInEx.BepInDependency") continue;
                        string min = "";
                        if (attr.ConstructorArguments.Count > 1) {
                            object arg = attr.ConstructorArguments[1].Value;
                            if (arg is string) min = (string)arg;
                            else if ((Convert.ToInt32(arg) & 1) == 0) continue;
                        }
                        requires[(string)attr.ConstructorArguments[0].Value] = min;
                    }
                    results.Add(new { File = Path.GetFileName(file), ID=plug.ConstructorArguments[0].Value,
                        Name=plug.ConstructorArguments[1].Value, Version=plug.ConstructorArguments[2].Value,
                        Requires=requires, Conflicts=conflicts });
                }
            }
        }
        Console.Write(new JavaScriptSerializer().Serialize(results));
        return 0;
    }
}

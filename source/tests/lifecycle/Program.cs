using System;
using System.Collections.Generic;
using System.Threading.Tasks;
using PlanetCrafterPlayerSync;

var signals = new LifecycleSignals();
const string inactive = "Coroutine couldn't be started because the the game object '";
const string collider = "Concave Mesh Colliders are not supported when used with dynamic Rigidbody GameObjects.";
Parallel.For(0, 28, _ => {
    signals.Observe(inactive + "TreeRoot(Clone)' is inactive!", "SpaceCraft.VegetationTree:UpdateConditions ()");
    signals.Observe(inactive + "GroupNetworkContainer(Clone)' is inactive!", null);
});
signals.Observe(collider + "\nGroupNetworkContainer(Clone)/Tree2Seed(Clone)/Container/Plant_11_1",
                "SpaceCraft.GroupNetworkContainer.StartAndStopPhysicsAfterDelayClientRpc ()");
signals.Observe(collider, "Private text");
signals.Observe("unrelated", "SpaceCraft.VegetationTree.OnEnable");
var got = new Dictionary<string, int>();
signals.Drain((target, frame, count) => got.Add(target + "/" + frame, count));
if (got.Count != 4 || got["tree-inactive/VegetationTree.UpdateConditions"] != 28 ||
    got["container-inactive/unknown"] != 28 || got["other-collider/unknown"] != 1 ||
    got["tree-collider/GroupNetworkContainer.StartAndStopPhysicsAfterDelayClientRpc"] != 1)
    throw new Exception("Unexpected lifecycle classification or count");
signals.Drain((_, _, _) => throw new Exception("Repeated window"));
Console.WriteLine("Lifecycle replay passed including concurrent pairs, unknown frames and drain.");

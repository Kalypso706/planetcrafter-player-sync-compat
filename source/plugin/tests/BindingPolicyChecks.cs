using System;
using PlanetCrafterPlayerSync;

internal static class BindingPolicyChecks
{
    internal static void Run(Action<bool, string> check)
    {
        BindingChord Parse(string value, BindingFormat format = BindingFormat.Auto, bool exact = false) =>
            BindingPolicy.Parse(value, format, exact);
        bool Overlap(BindingChord left, BindingChord right) => BindingPolicy.CanSharePress(left, right);

        check(Parse("<Keyboard>/home").Display == "Home", "Unity keyboard path");
        check(Parse("LeftBracket", BindingFormat.Key).Primary == "LeftBracket", "rover input-system key");
        check(Parse("<Mouse>/scroll/up").Display == "Wheel up", "wheel up binding");
        check(Parse("<Mouse>/scroll/down").Display == "Wheel down", "wheel down binding");
        check(!Overlap(Parse("<Mouse>/scroll/up"), Parse("<Mouse>/scroll/down")), "opposite scroll directions");
        check(Overlap(Parse("<Mouse>/scroll/up"), Parse("<Mouse>/scroll/up")), "same scroll direction");
        check(BindingPolicy.MatchesVersion(BindingPolicy.RoverVersions, "1.1.0"), "published rover controls");
        check(BindingPolicy.MatchesVersion(BindingPolicy.RoverVersions, "1.2.0"), "rover indicator release controls");
        check(!BindingPolicy.MatchesVersion(BindingPolicy.RoverVersions, "1.2.1"), "unknown rover controls need review");
        check(!BindingPolicy.MatchesVersion("1.1.0", "1.2.0"), "unrelated single-version rules stay exact");
        check(Parse("Alpha1").Primary == Parse("Digit1").Primary, "legacy and input-system digit aliases");
        check(Parse("Keypad1").Primary != Parse("Digit1").Primary, "keypad is separate");
        check(Parse("LeftAlt", BindingFormat.Key).Primary == "LeftAlt", "modifier can be a primary key");
        check(Parse("None").Unbound && Parse("").Unbound && Parse("Not set").Unbound, "unbound sentinel spellings");
        check(Parse("Ctrl+F", BindingFormat.Key).Invalid, "single-key config cannot store a chord");
        check(Parse("<XRController>/trigger").Invalid, "unverified device path is advisory");
        check(Parse("Ctrl+Q+F").Invalid, "unknown extra chord key is advisory");
        check(Parse("X + LeftShift", BindingFormat.MainKeyFirst, exact: true).Display == "LeftShift + X", "BepInEx main key is first");
        check(Parse("F + RightControl + LeftShift", BindingFormat.MainKeyFirst, exact: true).Display == "RightCtrl + LeftShift + F",
            "canonical sided modifiers");
        check(!Overlap(Parse("Ctrl+F", exact: true), Parse("Ctrl+Shift+F", exact: true)), "distinct exact chords");
        check(Overlap(Parse("F"), Parse("Ctrl+Shift+F", exact: true)), "unqualified single key shadows chord");
        check(!Overlap(Parse("LeftCtrl+F", exact: true), Parse("RightCtrl+F", exact: true)), "sided exact chords are distinct");
        check(Overlap(Parse("LeftCtrl+F", exact: true), Parse("Ctrl+F", exact: true)), "generic modifier includes left side");
        check(Overlap(Parse("RightCtrl+F", exact: true), Parse("Ctrl+F", exact: true)), "generic modifier includes right side");
        check(Overlap(Parse("<Mouse>/middleButton"), Parse("Middle", BindingFormat.StackMouse)), "matching mouse input paths");
        check(Parse("Shift", BindingFormat.StackMouse).Display == "Shift + Left-click", "whole-stack mouse behavior");
        check(!Overlap(Parse("LeftShift"), Parse("Shift", BindingFormat.StackMouse)), "keyboard and mouse have separate triggers");
        check(!Overlap(Parse("X"), Parse("X", BindingFormat.Gamepad)), "gamepad and keyboard X are distinct");
        check(Overlap(Parse("<Gamepad>/rightShoulder"), Parse("RB", BindingFormat.Gamepad)), "gamepad shoulder alias");
        check(Overlap(Parse("<Gamepad>/dpad/down"), Parse("DpadDown", BindingFormat.Gamepad)), "gamepad direction alias");

        var copy = Row("copy", "CopyBinding", Parse("<Mouse>/middleButton"), BindingContext.Gameplay);
        var stackClick = Row(BindingPolicy.StackGuid, "MoveStackMouseButton", Parse("Middle", BindingFormat.StackMouse), BindingContext.Inventory);
        Resolve(copy, stackClick);
        check(copy.Status == "shared" && stackClick.Status == "shared", "world and inventory mouse reuse");
        stackClick.Verified = false;
        Resolve(copy, stackClick);
        check(copy.Status == "advisory" && stackClick.Status == "advisory", "unknown context cannot claim safe reuse");

        var slot = Row(BindingPolicy.StackGuid, "MoveStackGamepadButton", Parse("RB", BindingFormat.Gamepad), BindingContext.Inventory);
        var quick = Row(BindingPolicy.StackGuid, "QuickStackGamepadButton", Parse("RB", BindingFormat.Gamepad), BindingContext.Gameplay);
        Resolve(slot, quick);
        check(slot.Status == "shared" && quick.Status == "shared", "RB contextual reuse");

        var store = Row(BindingPolicy.StoreGuid, "StoreItemsKey", Parse("L"), BindingContext.Gameplay);
        var stash = Row(BindingPolicy.StashGuid, "StoreItemsKey", Parse("L"), BindingContext.Gameplay);
        Resolve(store, stash);
        check(store.Status == "conflict" && stash.Status == "conflict", "unguarded L conflict");
        BindingPolicy.Resolve(new[] { store, stash }, true, false);
        check(store.Status == "protected" && stash.Status == "protected" && store.Reason.Contains("Quick Stash Nearby"), "confirmed L guard");
        var another = Row("other", "ToggleKey", Parse("L"), BindingContext.Gameplay);
        BindingPolicy.Resolve(new[] { store, stash, another }, true, false);
        check(store.Status == "conflict" && stash.Status == "conflict" && another.Status == "conflict", "guard cannot hide a third action");
        stash.Enabled = false;
        BindingPolicy.Resolve(new[] { store, stash }, true, false);
        check(store.Status == "unique" && stash.Status == "disabled", "disabled handler cannot conflict");

        var transfer = Row(BindingPolicy.StackGuid, "QuickTransferKeyboardKey", Parse("X"), BindingContext.Gameplay | BindingContext.Inventory);
        var beacon = Row(BindingPolicy.BeaconGuid, "DismissKey", Parse("X + LeftShift", BindingFormat.MainKeyFirst, true), BindingContext.All);
        Resolve(transfer, beacon);
        check(transfer.Status == "conflict" && beacon.Status == "conflict", "modifier shadow needs its guard");
        BindingPolicy.Resolve(new[] { transfer, beacon }, false, true);
        check(transfer.Status == "protected" && beacon.Status == "protected", "confirmed chord guard");
        transfer.Input = Parse("None");
        BindingPolicy.Resolve(new[] { transfer, beacon }, false, true);
        check(transfer.Status == "unbound" && beacon.Status == "unique", "unbound input cannot be protected or conflict");

        var descend = Row(BindingPolicy.StackGuid, "NoclipDescendC", Parse("C"), BindingContext.Gameplay);
        descend.Conditional = true;
        var mine = Row("aedenthorn.AutoMine", "ManualCheckKey", Parse("C"), BindingContext.Gameplay);
        Resolve(mine, descend);
        check(mine.Status == "advisory" && descend.Status == "advisory", "noclip C overlap conditional");
        BindingPolicy.Resolve(new[] { mine, descend }, false, false, true);
        check(mine.Status == "protected" && descend.Status == "protected" && descend.Reason.Contains("Left Ctrl"),
            "confirmed descent guard and fallback");
        var unknown = Row("other", "FireKey", Parse("<HID>/button"), BindingContext.All);
        Resolve(unknown, mine);
        check(unknown.Status == "advisory" && mine.Status == "unique", "opaque binding visible without inferred overlap");
        check(BindingPolicy.NamedBinding("CopyBinding", "General") && !BindingPolicy.NamedBinding("StoreRange", "Options"),
            "select binding fields without unrelated settings");
        check(BindingPolicy.Limit("a\nb\tc", 3) == "abc", "published text contains no controls");

        check(BindingPolicy.ReviewedBuildingSource(BindingPolicy.ArchitectGuid, "1.6.2",
            "6c4db6b9c96af981871b3f7360f69808a9cbd6ee562f3e9646ab071d2cbe8d59"), "reviewed ARCHITECT build");
        check(BindingPolicy.ReviewedBuildingSource(BindingPolicy.FreehandGuid, "1.0.1",
            "70abfefa9a9c7cd601a248262a3145719e52b13529f0e04e47a72807729bf845"), "reviewed Freehand Placement build");
        check(!BindingPolicy.ReviewedBuildingSource(BindingPolicy.ArchitectGuid, "1.6.2",
            "70abfefa9a9c7cd601a248262a3145719e52b13529f0e04e47a72807729bf845"), "same version with a different exact digest");
        check(!BindingPolicy.ReviewedBuildingSource(BindingPolicy.FreehandGuid, "1.0.2",
            "70abfefa9a9c7cd601a248262a3145719e52b13529f0e04e47a72807729bf845"), "new version requires review");

        var placement = new BindingPolicy.BuildingPairEvidence();
        placement.Add(BindingPolicy.ArchitectGuid, loaded: true, reviewed: true);
        check(!placement.Confirmed && !placement.Unresolved, "one provider cannot trigger the compatibility warning");
        var unloadedPlacement = placement;
        unloadedPlacement.Add(BindingPolicy.FreehandGuid, loaded: false, reviewed: true);
        check(!unloadedPlacement.Confirmed && !unloadedPlacement.Unresolved, "an unloaded second provider cannot form a pair");
        var missingProof = placement;
        missingProof.Add(BindingPolicy.FreehandGuid, loaded: true, reviewed: false);
        check(!missingProof.Confirmed && missingProof.Unresolved, "a missing or changed DLL proof makes the pair unresolved");
        placement.Add(BindingPolicy.FreehandGuid, loaded: true, reviewed: true);
        check(placement.Confirmed && !placement.Unresolved, "the verified loaded pair requires no input rows");
        var duplicatePlacement = placement;
        duplicatePlacement.Add(BindingPolicy.FreehandGuid.ToUpperInvariant(), loaded: false, reviewed: false);
        check(!duplicatePlacement.Confirmed && duplicatePlacement.Unresolved, "an ambiguous provider identity suppresses the compatibility warning");

        var architect = Row(BindingPolicy.ArchitectGuid, BindingPolicy.ArchitectActivate,
            Parse("LeftAlt", BindingFormat.Key), BindingContext.Building);
        var freehand = Row(BindingPolicy.FreehandGuid, BindingPolicy.FreehandHold,
            Parse("<Keyboard>/leftAlt"), BindingContext.Building);
        architect.RuntimeObserved = freehand.RuntimeObserved = true;
        Resolve(architect, freehand);
        check(architect.BuildingConflict && freehand.BuildingConflict && architect.Status == "advisory" &&
            freehand.Status == "advisory", "default keyboard placement overlap is advisory");
        check(architect.Reason.Contains("toggles Structured Deployment") && architect.Reason.Contains("disables grid snapping") &&
            architect.Reason.Contains(BindingPolicy.ArchitectRebind), "advisory names the effects and native rebind path");

        architect.Input = Parse("LeftShoulder", BindingFormat.Gamepad);
        freehand.Input = Parse("<Gamepad>/leftShoulder");
        Resolve(freehand, architect);
        check(architect.BuildingConflict && freehand.BuildingConflict && architect.Status == "advisory" &&
            freehand.Status == "advisory", "default controller overlap in either row order");
        architect.Input = Parse("RightShoulder", BindingFormat.Gamepad);
        Resolve(architect, freehand);
        check(!architect.BuildingConflict && !freehand.BuildingConflict && freehand.Status == "unique",
            "changing one controller binding clears the shortcut advisory");
        check(placement.Confirmed, "different controller bindings leave the verified compatibility warning in place");
        architect.Input = Parse("LeftAlt", BindingFormat.Key);
        Resolve(architect, freehand);
        check(!architect.BuildingConflict && !freehand.BuildingConflict, "keyboard and controller inputs never share their press");

        var freehandEvidence = new BindingPolicy.FreehandInputEvidence
            { ComponentEnabled = false, ActionEnabled = true, HandlerRegistered = true };
        freehand.Input = Parse("<Keyboard>/leftAlt");
        freehand.Enabled = freehandEvidence.ShortcutActive;
        Resolve(architect, freehand);
        check(architect.BuildingConflict && freehand.BuildingConflict && freehandEvidence.InactiveReason == null &&
            placement.Confirmed, "an enabled static action with its registered handler still overlaps during component inactivity");

        freehandEvidence.ActionEnabled = false;
        architect.Mod = "ARCHITECT";
        architect.Action = "Toggle Structured Deployment";
        freehand.Mod = "Freehand Placement";
        freehand.Action = "Hold to turn off grid snapping";
        freehand.Enabled = freehandEvidence.ShortcutActive;
        freehand.InactiveReason = freehandEvidence.InactiveReason;
        Resolve(architect, freehand);
        check(freehand.Reason.Length <= 200 && architect.Reason.Length <= 200,
            "both real placement advisories fit the published binding snapshot");
        check(!architect.BuildingConflict && !freehand.BuildingConflict && architect.Status == "advisory" &&
            freehand.Status == "advisory" && freehand.Reason.Contains("input action is currently disabled") &&
            freehand.Reason.Contains("both placement actions are active") && placement.Confirmed,
            "an inactive action reports an anticipated overlap and preserves the vendor warning");

        freehandEvidence.ActionEnabled = true;
        freehandEvidence.HandlerRegistered = false;
        freehand.Enabled = freehandEvidence.ShortcutActive;
        freehand.InactiveReason = freehandEvidence.InactiveReason;
        Resolve(freehand, architect);
        check(!architect.BuildingConflict && !freehand.BuildingConflict && freehand.Status == "advisory" &&
            freehand.Reason.Contains("currently unregistered"), "an enabled input with no hook is not an active collision");

        check(!default(BindingPolicy.FreehandInputEvidence).ShortcutActive &&
            default(BindingPolicy.FreehandInputEvidence).InactiveReason.Contains("Could not verify"),
            "absent action evidence cannot count as an active collision");
        freehand.InactiveReason = null;
        Resolve(architect, freehand);
        check(!architect.BuildingConflict && freehand.Status == "disabled", "disabled action cannot collide");
        freehand.Enabled = true;
        freehand.Input = Parse("");
        Resolve(architect, freehand);
        check(!architect.BuildingConflict && freehand.Status == "unbound", "empty effective path is unbound");
        check(placement.Confirmed, "unbound inputs leave the verified compatibility warning in place");

        freehand.Input = Parse("<Keyboard>/leftAlt");
        freehand.RuntimeObserved = false;
        freehand.Verified = false;
        Resolve(architect, freehand);
        check(!architect.BuildingConflict && architect.Status == "advisory" &&
            !architect.Reason.Contains(BindingPolicy.ArchitectRebind), "saved value alone cannot assert the live overlap");
        check(placement.Confirmed, "unreadable live controls leave confirmed placement proof intact");
        freehand.RuntimeObserved = freehand.Verified = true;
        architect.Option = "UA_ToggleSnapping";
        Resolve(architect, freehand);
        check(!architect.BuildingConflict, "the separate ARCHITECT snapping toggle is outside this advisory");

        architect.Option = BindingPolicy.ArchitectActivate;
        var otherBuilder = Row("test.building", "ToggleKey", Parse("LeftAlt"), BindingContext.Building);
        BindingPolicy.Resolve(new[] { architect, freehand, otherBuilder }, false, false);
        check(architect.Status == "conflict" && architect.Reason.Contains(BindingPolicy.ArchitectRebind) &&
            architect.Reason.Contains("test.building") && otherBuilder.Status == "conflict",
            "the advisory preserves a separate direct conflict");
    }

    private static void Resolve(BindingRow first, BindingRow second) =>
        BindingPolicy.Resolve(new[] { first, second }, false, false);

    private static BindingRow Row(string mod, string action, BindingChord chord, BindingContext scope) =>
        new BindingRow
        {
            Guid = mod, Mod = mod, Option = action, Action = action,
            Input = chord, Areas = scope, Enabled = true, Verified = true
        };
}

# Exchange Shuttle Control 1.0.0

For The Planet Crafter with BepInEx 5. Install the ZIP through your mod manager on the host or extract the DLL into BepInEx/plugins with the game closed. Restart the game. A guest alone cannot change the host's launch rules. Managed sessions may require matching builds.

## Ship a stack of 25

1. Link the Interplanetary Exchange Shuttle to the destination planet. Assign a delivery depot on that planet to each cargo type.
2. Enable the shuttle's automatic launch switch. Leave it off for manual trips.
3. In ModConfMenu, open **Exchange Shuttle Control** and **Auto Launch**. Select **ItemCount** and set **ItemThreshold** to **25**. These defaults apply to all automatic exchange shuttles on this host. Without the menu, edit the same keys in `BepInEx/config/com.supere989.exchangeshuttlecontrol.cfg` with the game closed.
4. Load 25 items. One stack of 25 and five stacks of five both qualify. This is a minimum. A shuttle with 32 items takes all 32. Allow at least five seconds after docking.

**Native** restores the game's fullness rule. **Disabled** stops automatic launches. Turn the shuttle's own automatic switch off before a manual override because the network request does not distinguish a manual click from a guest's fullness trigger.

## Where the cargo goes

The host checks the docked shuttle, linked planet, outbound item IDs, depot filters and available room. An unsafe load waits. At 98% flight progress the game calls the exchange task. The controller rechecks the shipment before allowing the game's own transfer. If the destination fills during flight the shuttle can return with its cargo. Clear space before retrying.

After a transfer the controller checks outbound IDs against the source and destination inventories. A requested return load is separate cargo. The game's normal return-order behavior can switch off automatic launch. No items are fabricated to cover a missing receipt. If another mod changes a transfer partway through, check the host's BepInEx log and both inventories before sending more. This check cannot make an external mod's work atomic.

The controller does not change global inventory capacity, Trade Rockets, or drone routing. Its decision is deterministic. Inspect the host's BepInEx/LogOutput.log for the shuttle inventory ID, holds, launches, Cargo receipt and periodic totals. For a confirmed 25-item trip look for 25 delivered, 0 retained, 0 missing, 0 ambiguous. Missing or ambiguous items pause that shuttle. Inspect both ends first. To clear a review pause, switch automatic launch off while docked, allow a polling cycle, then turn it back on.

The departure record and reservations live in host memory. After a world reload during a flight, the controller can check the remaining automatic cargo against current depots but cannot prove what was originally loaded. Manual trips and Native mode use the game's own delivery rules. The planner supports up to 10,000 cargo items, 10,000 items per checked receiving inventory and 128 assigned depots. These limits do not increase storage capacity.

## Test before using a production save

Use a disposable world. Start with 24 identical items and confirm the shuttle waits. Add one more, confirm one departure, and compare the depot increase against the 25 outgoing items. Repeat with mixed cargo and multiple matching depots. Fill a depot before launch and again during flight. Confirm each blocked item remains aboard. Repeat with two shuttles targeting the same depot, a guest connected, and a return order. Confirm the original outbound items arrive once and the return order is independent.

Build with `bash build.sh GAME_MANAGED BEPINEX_CORE NEW_OUTPUT_DIRECTORY` using the game's Managed folder, BepInEx core folder, .NET 8 SDK, rsvg-convert and zip. Remove only ExchangeShuttleControl.dll with the game closed to uninstall manually.

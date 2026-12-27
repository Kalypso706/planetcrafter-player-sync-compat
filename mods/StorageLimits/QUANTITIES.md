# Storage Limits 1.0.2

Open the logistics panel on a supported container or a docked Trade or Interplanetary Exchange Rocket. Select an item to set its quantities. The settings count individual units, including units stacked in the same slot.

| Setting | What happens |
| --- | --- |
| Demand maximum | New automatic deliveries stop when stored and committed units reach this count. Blank means unlimited. Zero blocks new deliveries. |
| Supply reserve | New drone assignments leave at least this many units in the source after accounting for units that drones are already set to collect. Blank means zero. |
| Supply batch limit | Limits how many units of this item can be committed for shipment from this source at once. Each completed task frees capacity. Blank means unlimited. Zero blocks new shipments. |

The host saves all edited quantities for one item together. Manual transfers and any deliveries already under way can finish. Reducing a quantity does not remove items from either inventory. The original Storage Limits cargo window can still edit Demand maximums separately.

## Runtime

```text
Logistics item selection -> quantity editor -> world, inventory and item validation
  -> background atomic write -> host applies the new quantity snapshot
  -> native or Inventory Stacking task factory checks the source reserve and batch
  -> destination check counts stored items, incoming drone tasks and pending transfers
  -> game schedules permitted transfers
```

The Trade Rocket feeder reads the same quantity snapshot for its direct transfers. If the settings cannot be read or are changing, automatic transfers for that inventory wait. Existing game recovery for drones carrying a displaced shipment can still redirect it so the game can finish the delivery. The decisions are deterministic. The BepInEx log records bindings, save outcomes, and counts of checks and suppressed drone tasks.

Run `dotnet run --project tests/StorageQuantityTests.csproj` for the offline quantity checks. Runtime verification also requires placing two drone tasks against one source, a matching destination near its limit, and checking actual cargo after two delivery cycles.

Keep the previous settings snapshot if rolling back to 1.0.1. This version writes rocket records the previous reader cannot load.

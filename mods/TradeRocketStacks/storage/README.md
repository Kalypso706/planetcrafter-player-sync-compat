# Storage Limits 1.0.2

Install as an update to Storage Limits. Keep a single copy of the plugin. Configure automation on the world host. Each item rule belongs to one inventory on one planet in one save.

## Logistics

Select an item in **Demand** or **Supply** to set its quantity. Use **Qty** on an existing selection to edit it. Leave a field blank to clear the restriction. Manual deposits and withdrawals remain available.

| Setting | Meaning |
| --- | --- |
| Demand maximum | Stop scheduling automatic intake once stored and reserved incoming units reach this count. Zero blocks automatic intake. |
| Supply reserve | Leave this many units at the source when scheduling a transfer. |
| Supply batch | Bound outgoing drone units in transit for this item, or units submitted per Trade Rocket Stacks transfer cycle. |

For example, keep 50 units at the source, ship up to 10 at a time and cap the destination at 250. If the source contains 56 and the destination has 248, at most two more units can be scheduled. Existing cargo stays in place. Deliveries already in flight can still arrive after a limit changes.

## Rocket workflow

Set Supply on your chosen storage and Demand on an unlinked Interplanetary Exchange Rocket. Bots handle this leg using their normal priority and eligibility rules. For the final leg, pair that Exchange Rocket with a docked Trade Rocket in **ModConfMenu → Trade Rocket Stacks → Configure Bulk Feed**. Use **Choose items** for a dedicated sales list. Remove purchased cargo before enabling the route. Leave auto-launch off during the first check.

The Trade Rocket's **Storage Limits** button also sets item caps without adding a drone Demand entry. This avoids direct drone deliveries when all cargo should pass through the Exchange Rocket.

## How it works

The logistics item editor saves rules asynchronously. The drone scheduler checks the source stock and reservations before assigning a task. Trade Rocket Stacks reads the same rules before moving cargo. Storage Limits logs saved edits, rejected operations and routing counts in BepInEx. Routing decisions are deterministic.

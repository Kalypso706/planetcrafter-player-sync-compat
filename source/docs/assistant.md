# Player Sync Assistant preview

Open **Assistant** in the desktop and enable chat and diagnostics. Ask which packages are active, why a Host attempt failed, or which changes would remove a mod from a copy. In the game, open **F7 → AI Assistant**. Each game session has its own conversation. Review and save profile changes on the desktop.

## Run with a private gateway

This preview needs a local sync-server. A public Player Sync installation alone cannot serve inference. Keep the existing multiplayer server selected. Start the private service on the same computer as the monitor. Use an OpenAI-compatible Pangolin base URL ending in /v1 and a model that supports tool calls. On a KWallet workstation, substitute the gateway URL, model and existing wallet entry below.

```sh
export PLAYER_SYNC_ASSISTANT_BASE_URL='https://gateway.example.org/v1'
export PLAYER_SYNC_ASSISTANT_MODEL='your-model'
kwsecret exec -e 'PLAYER_SYNC_ASSISTANT_API_KEY=FOLDER/ENTRY' -- \
  ./sync-server -listen 127.0.0.1:49391 -registry=false -state "$HOME/.local/state/playersync-preview"
```

In a separate terminal set `PLAYER_SYNC_ASSISTANT_DEV_ORIGIN=http://127.0.0.1:49391` in the environment of the desktop launcher before starting it. An already running monitor keeps its original environment. Keep the key with the server process only. Use a trusted single-user machine because other local processes can also call this listener. Never publish the local endpoint through a reverse proxy.

## What happens during a request

To ask about an inactive profile, open [Profiles](profile-inventory.md), select one or two profiles and choose **Ask Assistant**. The first selected profile is source-1 and the comparison is source-2. These references apply to the current request. The inventory tools report local evidence and can propose a copy for review.

1. A desktop worker gathers the selected manager, package IDs, local dependency status and relevant runtime evidence. A Host mismatch adds expected and loaded counts and missing or unexpected IDs. The worker checks the bytes against the captured digest before classifying a missing assembly. A supporting DLL can explain a count difference. It still needs file verification.
2. With consent enabled, game errors can trigger analysis using the exception class. Avoid putting sensitive information in chat. Questions, recent conversation and selected evidence can reach the configured model. The assistant does not attach full logs, save files or DLL contents. Existing diagnostic reporting is separate.
3. Eino runs the tool loop in sync-server. The model can inspect evidence, compare assembly roles, examine profile selections and propose actions. The desktop handles local operations. Review a dependency check or name and save an inactive copy. The desktop rechecks the profile revision and proposed local additions. The active deployment stays in place.
4. Check dependencies and validate the copy before playing. A draft is not proof that a profile launches, that every source is public, or that a publisher has authenticated the files. Host and guest checks still apply.

## Troubleshooting

Check the private server's `GET /api/status` assistant section for enabled state, active requests, outcomes and per-tool counts. Rejected requests and tool errors have reason-only events. Desktop diagnostics count queued incidents, repeats, expired results, proposals and saves. If a request fails, verify the port, gateway configuration and model tool support. Turn off the desktop setting to stop assistant requests.

# How Player Sync works

```mermaid
flowchart LR
  Game[BepInEx and F7] -->|Local drafts| Inbox[Profile outbox]
  Game -->|LogOutput.log| Monitor[Background watcher]
  Inbox --> Monitor
  Monitor <-->|Loopback dashboard and health marker| UI[Electron desktop window]
  UI -->|Lifecycle and policy events| Monitor
  UI -->|Check setup or Play| Preflight[Active profile and deployment checks]
  Preflight -->|Specific blocker and local repair actions| UI
  Preflight -->|Launch and preflight outcomes by reason| Monitor
  Preflight -->|Only Play after successful checks| Game
  UI -->|Invite, compare phrase, confirm or end| Support[Temporary AI Support worker]
  Support <-->|One-time encrypted offer and reply| Exchange[Profile exchange service]
  Support <-->|Encrypted setup summary and suggested step| Mailboxes[Two temporary relay mailboxes]
  Mailboxes <--> Helper[Helper monitor]
  UI -->|Review required builds and create a direct code| Direct[Host pairing worker]
  Direct <-->|Encrypted one-time signaling| Exchange
  Exchange <-->|Redeem code and return answer| Guest[Guest pairing worker]
  Direct -->|Required DLLs over WebRTC| Guest
  Guest -->|Check hashes and preview changes| ReviewSync[Guest installation review]
  ReviewSync -->|Local approval with game closed| InstallSync[Stage, back up, apply and verify]
  InstallSync -->|Completion or rollback status| UI
  Assistant[Local support CLI] -->|Status, suggest or end over loopback| Helper
  Support -->|Player reviews one suggestion| UI
  Releases[Signed GitHub desktop releases] -->|Verify catalogue and matching edition| Update[Background desktop update worker]
  Update -->|Bounded download and archive verification| Stage[Pending desktop bundle]
  Stage -->|Verified again on next true launch| Launcher[Desktop launcher]
  Launcher -->|After game closes, start matching desktop and monitor| UI
  Launcher -->|Restore working version after failed readiness| Recovery[Previous desktop bundle]
  Update -->|Update state and counters| Monitor
  Launcher -->|Activation, deferral and recovery outcomes| Monitor
  UI -->|Pause, resume or check| Update
  UI -->|Manager selection and an explicit rescan| Discovery[Find deployed BepInEx installations]
  Discovery -->|Verified game folder or manager profile| Setup
  Discovery -->|Scan counts and unresolved candidates| Monitor
  Game <-->|Selected binding session and local CSRF| Friends[Consent and session coordinator]
  Game <-->|Channel 0x5053 and native friend identity| Peer[Steam friend running the game]
  UI <-->|Requests, permissions and revocation| Friends
  Monitor -->|Bounded error categories and DLL checksums| Friends
  Friends -->|Status counters and rejected actions| Monitor
  UI -->|Review and send one attachment or pack| Friends
  Friends <-->|Both approve, encrypted crash diagnostics only| Relay[HTTPS in-memory mailbox]
  Bundle[Embedded F7 archives] -->|Verify hashes and DLL| Setup[Full-Auto setup]
  UI -->|Review selected profile| Setup
  Setup -->|Recheck ownership and revision| Manual[Closed-game manual installation]
  Setup -->|Export matching package| Manager
  Setup -->|Direct import package| Game
  Setup -->|Outcomes and blocked attempts| Monitor
  Game -->|Startup version evidence| Setup
  UI -->|Selected guest profile| ListScan[Bounded DLL inventory]
  UI -->|Create, edit or clone| Profiles[Private ModPack profiles]
  ListScan -->|Select deployed builds| Profiles
  UI -->|Paste project URL| Source[Validate and normalize source link]
  Source -->|Unmatched reference| Profiles
  Profiles -->|Choose local ZIP| ReviewZIP[Inspect archive and hash DLL without loading]
  ReviewZIP -->|Explicit local install with game closed| Receipt[Owned plugin directory and private receipt]
  Receipt -->|Verify ownership and contents before removal| ListScan
  ReviewZIP -->|Export for manual import| Manager
  ReviewZIP -->|Pin build and keep link| Profiles
  ReviewZIP -->|Outcomes and blocked changes| Monitor
  Profiles -->|Linked profiles include source URLs and labels| Code
  Profiles -->|Explicit export of IDs, versions, digests and roles| Code
  Code -->|Preview and save locally| Profiles
  Profiles -->|Compare two lists or check installed files| Plan[ModPack review]
  Monitor -->|Binding status and freshness| Plan
  Plan -->|Activation or restore| Targets[Current and previous targets per installation]
  Targets -->|Manual steps for the player| Manager
  Targets -->|Host or guest launch request| Launch[Recheck deployment and bridge]
  UI -->|Overview save and activation| Targets
  Targets -->|Player chooses to share the active ModPack| Pair[One-time pre-launch pairing]
  Pair -->|Short-lived encrypted payload| PairRelay[One-time ModPack mailbox]
  Pair -->|Friend reviews a received ModPack| Profiles
  Launch -->|Verified route| Steam[Steam modded launch]
  Launch -->|Needs manager action| Manager
  Launch -->|Host or Guest presses Play| Play[Time-limited gameplay matching]
  Steam -->|Fresh game session| PlayBridge[Gameplay Steam bridge]
  Play -->|Armed for the selected installation| PlayBridge
  PlayBridge -->|Complementary Play roles with one Steam friend| PlayPeer[Friend's gameplay Steam bridge]
  PlayPeer -->|Mod IDs, versions and checksums| PlayCompare[Friend mod comparison]
  PlayCompare -->|Match, review or timeout| Monitor
  Plan -->|Conflicts and skipped checks| Monitor
  ListScan -->|Names, known versions and digests| Code[Offline mod list code]
  Code -->|Review and recheck selected files| File[Local .pcmodpack file]
  File -->|Read bounded text locally| Compare
  Code -->|Host pastes and reviews| Compare[Compare with host files]
  Compare -->|Exact published builds| Links[Locally trusted release links]
  Links -->|Host chooses import| Manager
  Compare -->|Unrecognized builds| Review[Manual review]
  UI -->|Player reviews and sends| API[Report intake]
  API --> Private[Private triage]
  Private -->|Maintainer reviews| Build[Reproduce and build fix]
  Build -->|GitHub project| PR[Upstream pull request]
  Build --> Sign[Offline signing]
  PR -->|PR URL| Sign
  Sign -->|Authenticated publish| Catalogue[Public repair catalogue]
  PR -->|Confirmed merge| Retire[Revoke repair]
  Retire --> Catalogue
  Catalogue -->|Event then refresh| Monitor
  Sign --> Index[Signed GitHub package index]
  Index --> Catalogue
  UI -->|Verified ZIP export| Manager[Vortex, r2modman or Thunderstore Mod Manager]
  UI -->|Verified single DLL archive| Import[ModConfMenu import preview]
  Import -->|Player approves destination| Game
  Game -->|Disabled IDs and pending imports| Monitor
  Game -->|Loaded plugins, settings and registered hooks| Guards[Feature collision guards]
  Guards -->|Per-feature decisions and counts| Game
  Guards -->|Transition log| Monitor
  Game -->|Recognized controls and contexts| Bindings[Local binding inventory]
  Bindings -->|Profile snapshot| Monitor
  Game -->|Loaded plugins and selected gameplay settings| Snapshot[Local compatibility snapshot]
  Snapshot -->|Opt-in guest manifest| Native[Native connection approval]
  Snapshot -->|Managed host policy| Compare[Compare guest requirements]
  Native -->|Game version and session accepted| Compare
  Compare -->|Compatible| Spawn[Player creation and world sync]
  Compare -->|Rejected| Review[Guest discrepancy review]
  Review -->|Session-bound local receipt| Monitor
  Review -->|Player approval for supported values| Settings[Local settings and undo]
  Settings -->|Refresh before retry| Snapshot
  Spawn -->|Managed peers only| Probe[Periodic challenge and response]
  Probe -->|Fresh compatibility check| Review
  Probe -->|Unmatched optional builds| Extras[Host review without disabling mods]
  Game -->|Error or fatal log| Prompt[Five-second player choice]
  Prompt -->|Local, default or interrupted timeout, delivery failure| Inbox
  Prompt -->|Submit or opted-in visible timeout| Bridge[Loopback session and consent check]
  Inbox -->|Saved text-only errors| List[F7 Report a bug]
  List -->|Reviewed selection with original report IDs| Bridge
  Bridge -->|Receipt permits cleanup of matching draft| Inbox
  Bridge -->|Summary and source| API
  Private -->|Kind, mod and normalized summary| Groups[Private duplicate groups]
  Manager -->|Install, update or remove| Companion[Independent companion]
  Monitor -->|Short-lived authorization| Companion
  UI -->|Manual profiles only| Journal[Local repair journal]
  Journal -->|Exact file match, game closed| DLL[Mapped plugin DLL]
  Retire -->|Verified handback| Journal
```

## Boundaries

Overview guides players through manager discovery, a private ModPack profile, friend sync and a checked launch. The browser requests discovery asynchronously when the player chooses a manager. A fresh installation with one usable match is selected automatically. Switching a saved installation requires review, and ambiguous results stay selectable. Settings and Full-Auto setup retain the manual path. Discovery publishes counts and unresolved cases through Activity, and the profile and launch steps use the existing conflict and outcome counters. Matching is deterministic.

When a player presses Play as Host or Guest, the checked launch arms mod comparison for the selected installation and new game session. Two players can match automatically with complementary roles. If more than one playing Steam friend is available, the desktop asks the player to select the intended friend. The gameplay bridge only exchanges deployed mod IDs, versions and checksums. Steam Friends support has its own consent and transport. Players review mod differences and join the game through Planet Crafter.

The Electron desktop window attaches to a compatible monitor on the local loopback address or starts its bundled monitor. The renderer is sandboxed and serves the dashboard on that one origin. External links require a player choice. The window keeps monitoring active when closed to the system tray. Quitting the app only stops a monitor started by that app instance.

The 0.3.1 bridge makes local decisions for [supported versions and controls](../deploy/manager/README.md). A shared game method alone does not establish a conflict. The bridge checks the participating plugins and their hooks, then limits the change to a competing callback or the affected display scale. Each rule can be turned off independently. No conflict decision depends on network access, a probabilistic score or the desktop app.

The desktop reads a bounded, local binding snapshot. Its session identifier connects an explicit in-game submission to the currently selected profile. The report route also requires the desktop's normal origin and CSRF checks. A file in the outbox never grants permission to send. Binding rows stay on the player's machine.

Direct import is limited to the Player Sync reporting bridge. The desktop checks the signed archive digest and the single DLL payload before export. The game importer resolves the plugin ID and proposes a destination. Review this path even if the desktop found no matching filename. A queued replacement, a file on disk and a load message in the last log are independent signals. Only the game can confirm that the new actions work.

The player chooses the BepInEx tree. The game add-on queues files within that tree. No credentials are needed to file a report. Anyone with access to a local profile may be able to read its drafts. Check logs and images for names, chat, invite codes and identifying details before sending. Automatic redaction can miss information.

The server separates public catalogue and intake routes from the maintainer listener. Use an authenticated private tunnel to the latter. The server receives a public verification key. A maintainer signs release data on a separate machine. Distribute that public key with your client build. Keep signing and triage credentials in a secret manager.

Only apply repairs from a maintainer you trust. A valid signature authenticates the publisher. A modified DLL can execute code with your account's privileges. If a mod manager deploys another version, rescan and check the new digest. Never force a repair over an unrecognized file.

## Operational evidence

Watch the desktop connection and incident history, the plugin counters in LogOutput.log, server status and service logs. The desktop Activity view shows window lifecycle and policy events after it connects to a compatible monitor. Startup failures appear in the desktop app. The local journal records the identity and hashes of each repair. Check conflicts manually. An upstream merge can precede the author's compiled release. Reverting the exact community change restores the previous bytes until you install that release through your usual manager.

Monitoring and repair eligibility use deterministic checks. No model decides whether to publish or install code.

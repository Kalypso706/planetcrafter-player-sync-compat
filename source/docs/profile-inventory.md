# Profile inventory

## Which profile will play?

Choose a profile for The Planet Crafter in your mod manager. Leave Player Sync open. With r2modman or Thunderstore Mod Manager, Player Sync follows the profile the manager saves as selected. With Vortex, keep the Player Sync Profiles extension enabled.

When Player Sync offers to deploy the selected Vortex profile, choose **Host a session** or **Join a session**. Vortex will deploy the profile on this computer. Player Sync checks the result before launching. If Vortex is already working, wait for it to finish. If Player Sync still asks for manual deployment, open **Mods** in Vortex and choose **Manual apply (Deploy)** from the **…** menu. Some versions call it **Deploy Mods**.

Keep Planet Crafter closed during a signed desktop update. Once the new desktop starts successfully, Player Sync updates its in-game mod (the bridge) in the selected profile if it recognizes the installed package. This automatic step covers one profile per release. Follow progress in **Game setup** or **Activity**.

- **Vortex** may restart to load the updated Profiles extension. Let Vortex finish deploying the selected profile.
- **r2modman** must be closed before Player Sync can replace the package. If prompted, quit r2modman and leave Player Sync open.

Check **Game setup** if Player Sync cannot identify the package. Keep one enabled copy of the bridge. **Host a session** and **Join a session** can also update an older bridge when you use a different profile.

Check the manager and profile name on the main screen. **Host a session** and **Play** use the verified files from that selection. You can skip creating a Player Sync list. If you select another profile while playing, your current game keeps the mods it loaded. The new selection takes effect on the next start. If Player Sync cannot confirm your choice, select the profile in the manager again and check the message on the main screen.

On the guest PC, open **Join a session** to check Steam setup. Keep Player Sync running and the game closed. Accept the host’s normal Steam invitation with **Play Game**. The Steam helper waits while Player Sync prepares the required files in a temporary profile, then continues that same launch. Your usual manager profile stays intact. The host does not need to send another link.

## Guest session history

Open **Advanced Options** and expand **Guest session history** when you are a guest or between sessions. **Refresh history** checks which files can still be reused. The ten most recent attempts stay on this PC. **Prepared** means the files were ready. **Joined** means the game confirmed you entered the world from the invitation. Joining with a session code can show **Prepared** without a confirmed arrival.

Player Sync keeps verified mod files when they are eligible for reuse. Shared files count once in the cache and can serve several visits. Older files can expire to make room. The next invitation checks the host's current requirements, even when every file is cached. This history excludes profile names, friend IDs and invitation codes.

## Inspect profiles

Open **Profiles** in the desktop header and choose **Refresh profiles**. Under **Profile to inspect**, choose a profile and expand **Inspect inventory**. If two profiles have the same name, use their manager, identifier and active or deployed indicators to distinguish them. Display names can change. Player Sync uses a separate identifier for each profile.

## What the inventory can establish

| Source | Evidence | Limits |
| --- | --- | --- |
| r2modman and Thunderstore | The profile folder, manager package selections and readable plugin files | Missing metadata can leave the package selection unknown. |
| Vortex | The connector's per-profile selection and files from the corresponding staging folders | Staged files can differ from the deployment after conflicts or manager rules. |
| Saved ModPacks | Pinned selections, versions and file digests | Pins describe what the profile requests. Local files can change later. |
| Managed snapshots | Captured package selections and stored file information | The original manager profile may have changed since capture. |

Use the Vortex connector bundled with your desktop build. Keep Vortex open during refresh. Older connectors can list profile names while supplying enabled packages for just one profile. An unavailable selection is unknown. Never use the active profile's package list to fill an inactive profile.

The connector writes `vortex-profile-inventory.json` alongside `vortex-profiles.json`. A shared timestamp binds the two snapshots. The desktop checks the installation and instance, then reads the staging folders selected by the profiles. A staged package checksum covers a manifest of relative filenames and digests. Compare that checksum only with a digest made the same way.

A Vortex profile can retain a selection for a package that is no longer installed. Player Sync lists that request separately as a missing selection and excludes it from the enabled count. A ZIP in the download cache alone cannot confirm installation. After Vortex restarts, the active profile can be visible while the connector waits for a fresh deployment event to confirm deployment.

## Compare and save

Your mod manager controls the files available to the game. A saved Player Sync list records mods and versions for comparison. It can differ from the deployment after you add, remove or update a mod in your manager.

In **Advanced Options**, select the saved list under **Profile to manage**. **Review installed mods missing from this profile** compares that list with the game folder on this PC. Check the source, destination and proposed additions before saving. For example, if Vortex has twelve mods and the saved list includes ten of those, the review shows the other two. Cancel leaves the list untouched.

Saving an inactive list keeps it inactive. Saving an updated active list changes future checks that use that list. Neither action switches your manager profile or changes the installed files. Existing saved entries remain in the list, including ones currently missing from the game. Updating the recorded version of the Player Sync game mod is a separate choice when available.

Select a second profile under **Compare with** and choose **Compare profiles**. The first profile is the target. A missing DLL is required by that target and absent from the second profile. Matching package names alone cannot establish a matching build. Review differing files, dependency warnings and missing evidence. Use **Validate local files** to recheck the source. If the inventory changes during review, refresh and repeat the comparison.

Expand **Clone profile**, enter a new name and choose **Save inactive clone**. This creates an inactive Player Sync ModPack with DLL selections and pins. Keep the original packages for their loader, patchers, assets and settings. Saving does not deploy files, start the game, or duplicate a manager's settings. Validate the intended deployment and launch before inviting another player.

Local inspection cannot authenticate a publisher release. That requires matching the exact published artifact against a trusted release record. Runtime registration is a separate check, since supporting libraries can be present on disk without registering as plugins.

## Test the active Vortex profile

If Player Sync shows **Confirm Vortex deployment**, keep Vortex open and confirm the profile you want to use. Close the game before choosing **Update through Vortex**. If the update stopped after Vortex installed the new mod, **Finish profile update** verifies that installation and saves its version to your active Player Sync profile. The profile name stays the same. Use **Check dependencies** to refresh the result after a manual deployment.

Close the game and choose **Validate and prepare copy** for the active Vortex profile. Player Sync compares enabled packages with deployed files and checks available matching archives. Identical DLLs can come from more than one package. If Vortex placed a verified plugin outside the loader's plugin directory, Player Sync can include it in an isolated copy. Review any missing archive evidence or unresolved dependencies before playing.

Choose **Play isolated copy** to recheck the profile and launch Steam with the copy's BepInEx preloader. This leaves the Vortex deployment in place. The copy isolates mod files. The game can still access your usual saves. Stay at the main menu to test startup without loading a world.

Player Sync checks file integrity for both plugins and supporting libraries. Only plugin entry points are expected to register with BepInEx. A successful file check alone cannot prove that the game loaded those plugins.

## Assistant

The local inventory works with AI disabled. When using the [Assistant](assistant.md), select the profiles you want to discuss. The model uses profile references and summarized evidence. Profile names, installation paths and full file digests stay out of the inventory sent to the model. Keep private information out of typed questions. Review the source and choose the copy's name locally before saving.

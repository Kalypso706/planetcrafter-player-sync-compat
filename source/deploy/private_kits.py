"""Assemble the two private test kits from independently verified builds."""
from hashlib import file_digest
from io import BytesIO
import json
from pathlib import Path
import sys
from zipfile import ZipFile, ZIP_STORED, ZIP_DEFLATED


def digest(path):
    with path.open('rb') as f:
        return file_digest(f, 'sha256').hexdigest()


def vortex(package, dll):
    output = BytesIO()
    with ZipFile(package) as src, ZipFile(output, 'w', ZIP_DEFLATED) as dest:
        dest.writestr(dll, src.read('plugins/' + dll))
    return output.getvalue()


def assemble(build, mods, output):
    feed = build / 'desktop.json'
    data = json.loads(feed.read_text())
    version = data['version']
    if data['channel'] != 'private-session' or not data['signature']:
        raise ValueError('Signed private update metadata is required')
    output.mkdir()
    sums = []
    for platform, manager, start in [('windows', 'Vortex', 'player-sync.exe'),
                                      ('linux', 'r2modman', './player-sync')]:
        archive = build / 'packages' / f'PlanetCrafter-Player-Sync-Full-Auto-{version}-{platform}-x64.zip'
        asset, = [a for a in data['assets'] if a['platform'] == platform]
        if digest(archive) != asset['sha256'] or archive.stat().st_size != asset['size']:
            raise ValueError('Desktop does not match the signed manifest')
        kind = 'vortex' if platform == 'windows' else 'thunderstore'
        bridge = build / 'bridge' / f'PlanetCrafterPlayerSync-{version}-{kind}.zip'
        kit = output / f'PlayerSync-{version}-Private-{platform}-x64.zip'
        deploy = 'Use Install From File. Choose BepInEx (plugins) if asked. Enable all three and click Deploy Mods.' if platform == 'windows' else 'Use Settings > Import local mod for each archive.'
        guide = f"""PLAYER SYNC {version}   •   PRIVATE CO-OP TEST   •   {manager}

You can download and extract this kit during play. Finish the session and
save before changing game files. Leave your current installation available.

FIRST INSTALL
1. Quit Planet Crafter and quit Player Sync from its tray.
2. Extract the ZIP inside Desktop into a new folder. Keep all files together.
3. In your active {manager} profile, install the three ZIPs under Mods.
   {deploy}
   Replace older copies of each plugin. Keep one copy per plugin.
   Keep BepInEx 5, ModConfMenu and Inventory Stacking 2.0.7 installed.
4. Start {start} from the extracted desktop folder. Select your actual
   manager profile and check dependencies. Both players need the same build.
5. The host starts an online world and sends a fresh Steam invitation.
   Check the loaded plugins before enabling any cargo routes.

FUTURE PRIVATE UPDATES
On a desktop that already supports private updates, copy the newer Desktop ZIP
and desktop.json into the Update folder under Desktop updates. Copy the ZIP first.
Keep the ZIP intact. Updates are verified and prepared during play.
The desktop switches only when idle. Save edits and return to an idle screen.
A new game DLL requires a game restart. Use your manager for manager-owned
mods. The desktop update does not install the two gameplay mods.

TRADE
The host sets item limits in Logistics. Open ModConfMenu > Trade Rocket
Stacks > Configure Bulk Feed. Start with one selected commodity, an empty
Trade Rocket, no purchase orders, and automatic launch off. Verify the cargo
count before allowing sales. See the two included guides for details.
"""
        with ZipFile(kit, 'x', ZIP_STORED) as out:
            out.writestr('START HERE.txt', guide)
            out.write(archive, 'Desktop/' + archive.name)
            out.write(feed, 'Desktop/desktop.json')
            out.write(bridge, 'Mods/' + bridge.name)
            for name, ver in [('StorageLimits', '1.0.2'), ('TradeRocketStacks', '1.0.0')]:
                package = mods / f'Local-{name}-{ver}.zip'
                with ZipFile(package) as src:
                    out.writestr(f'Guides/{name}.md', src.read('README.md'))
                if platform == 'windows':
                    out.writestr(f'Mods/{name}-{ver}-vortex.zip', vortex(package, name + '.dll'))
                else:
                    out.write(package, 'Mods/' + package.name)
        sums.append(f'{digest(kit)}  {kit.name}\n')
    with (output / 'SHA256SUMS.txt').open('x') as f:
        f.writelines(sums)


if __name__ == '__main__':
    assemble(*(Path(p) for p in sys.argv[1:]))

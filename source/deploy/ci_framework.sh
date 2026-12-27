#!/usr/bin/env bash
# Extract only the reference assemblies required by plugin/build.sh.
set -euo pipefail
dest=${1:?Pass an empty destination directory}
mkdir -p -- "$dest"
if [[ -n "$(ls -A -- "$dest")" ]]; then
    echo "Choose an empty directory for the .NET reference assemblies." >&2
    exit 2
fi
# The game's Mono framework resolves different overloads than .NET Framework 4.7.2.
# Use stock Mono references only during compilation. No runtime is installed.
version=6.12.0.199+dfsg-6
extract_reference() {
    local package=$1 digest=$2 path=$3
    local name="${package}_${version}_all.deb" target="$dest/${path##*/}"
    curl -fsSL --retry 3 --max-time 180 --proto '=https' \
        "https://deb.debian.org/debian/pool/main/m/mono/$name" -o "$dest/$name"
    printf '%s  %s\n' "$digest" "$dest/$name" | sha256sum --check
    ar p "$dest/$name" data.tar.xz | tar -xJO -- "./usr/lib/mono/$path" > "$target"
    test -s "$target"
}
extract_reference libmono-corlib4.5-dll fcbfdadad96e8571e9fdd92085a4933490b07872ef8dd88f70299984696740a0 4.5/mscorlib.dll
extract_reference libmono-system4.0-cil 0e25eca36531e84d74ded22fbcce0688fac7b72906f619a9573e965b561c2096 gac/System/4.0.0.0__b77a5c561934e089/System.dll
extract_reference libmono-system-core4.0-cil 8ef1fae6d0a0287fe7801f5f45d6b75a57df04144e995816b9fae179b789b4a6 gac/System.Core/4.0.0.0__b77a5c561934e089/System.Core.dll
extract_reference mono-devel cd3427e48ff697ab89292e886a9bfd213a8123db487f690270e763e510f54f89 4.5/Facades/netstandard.dll

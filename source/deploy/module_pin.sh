# Share key selection between the bridge and desktop build entry points.
select_player_sync_module_key() {
    local production_key="$1/deploy/release-module-key.json"
    local requested_key=${PLAYER_SYNC_MODULE_PUBLIC_KEY:-}
    local private_build=${PLAYER_SYNC_PRIVATE_BUILD:-}

    if [[ -n $private_build && ! $private_build =~ ^[1-9][0-9]{0,8}$ ]]; then
        echo 'PLAYER_SYNC_PRIVATE_BUILD must be a positive build number of at most nine digits.' >&2
        return 2
    fi
    if [[ -n $requested_key ]]; then
        if [[ ! -f $requested_key || ! -r $requested_key ]]; then
            echo 'The requested repair verification key is missing or unreadable.' >&2
            return 2
        fi
        requested_key=$(realpath -e -- "$requested_key") || return 2
    fi
    if [[ -z $private_build ]]; then
        if [[ ! -f $production_key || ! -r $production_key ]]; then
            echo 'The production repair verification key is missing or unreadable.' >&2
            return 2
        fi
        if [[ -n $requested_key ]] && ! cmp -s -- "$requested_key" "$production_key"; then
            echo 'Public builds require the production repair verification key.' >&2
            return 2
        fi
        requested_key=$production_key
    fi
    export PLAYER_SYNC_MODULE_PUBLIC_KEY="$requested_key"
}

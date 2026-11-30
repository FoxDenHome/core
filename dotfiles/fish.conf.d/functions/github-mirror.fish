function github-mirror -d 'Create a GitHub push mirror for the git.foxden.network repo in the current directory'
    set -f forgejo_host 'git.foxden.network'
    set -f forgejo_api "https://$forgejo_host/api/v1"
    set -f github_owner 'Doridian'

    function __github-mirror-detect-license -a text
        # Collapse whitespace so wrapped license lines match
        set -l text (string replace -ra '\s+' ' ' -- $text)
        # License titles are at the top; full texts (e.g. GPL-3.0) mention other licenses further down
        set -l head (string sub -l 300 -- $text)

        set -l spdx (string match -ri -g 'SPDX-License-Identifier: *([A-Za-z0-9.+-]+)' -- $text)
        if test -n "$spdx"
            echo $spdx[1]
            return 0
        end

        if string match -qi '*GNU AFFERO GENERAL PUBLIC LICENSE*' -- $head
            echo 'AGPL-3.0'
        else if string match -qi '*GNU LESSER GENERAL PUBLIC LICENSE*' -- $head; or string match -qi '*GNU LIBRARY GENERAL PUBLIC LICENSE*' -- $head
            echo 'LGPL'
        else if string match -qi '*GNU GENERAL PUBLIC LICENSE*Version 3*' -- $head
            echo 'GPL-3.0'
        else if string match -qi '*GNU GENERAL PUBLIC LICENSE*Version 2*' -- $head
            echo 'GPL-2.0'
        else if string match -qi '*Apache License*Version 2.0*' -- $text
            echo 'Apache-2.0'
        else if string match -qi '*Mozilla Public License*2.0*' -- $text
            echo 'MPL-2.0'
        else if string match -qi '*Eclipse Public License*' -- $text
            echo 'EPL'
        else if string match -qi '*European Union Public Licen*' -- $text
            echo 'EUPL'
        else if string match -qi '*Permission is hereby granted, free of charge*' -- $text
            echo 'MIT'
        else if string match -qi '*Redistribution and use in source and binary forms*Neither the name*' -- $text
            echo 'BSD-3-Clause'
        else if string match -qi '*Redistribution and use in source and binary forms*' -- $text
            echo 'BSD-2-Clause'
        else if string match -qi '*Permission to use, copy, modify, and/or distribute this software for any purpose*provided that the above copyright notice*' -- $text
            echo 'ISC'
        else if string match -qi '*Permission to use, copy, modify, and/or distribute this software for any purpose*' -- $text
            echo '0BSD'
        else if string match -qi '*free and unencumbered software released into the public domain*' -- $text
            echo 'Unlicense'
        else if string match -qi '*CC0 1.0 Universal*' -- $text
            echo 'CC0-1.0'
        else if string match -qi '*Boost Software License*' -- $text
            echo 'BSL-1.0'
        else if string match -qi '*Altered source versions must be plainly marked*' -- $text
            echo 'Zlib'
        else if string match -qi '*The Artistic License 2.0*' -- $text
            echo 'Artistic-2.0'
        else if string match -qi '*DO WHAT THE FUCK YOU WANT TO PUBLIC LICENSE*' -- $text
            echo 'WTFPL'
        else
            return 1
        end
    end

    # Find the git.foxden.network remote
    set -f owner
    set -f repo
    for remote in (git remote 2>/dev/null)
        set -l url (git remote get-url $remote)
        set -l m (string match -r -g '^(?:[a-z+]+://)?(?:[^@/]+@)?git\.foxden\.network(?::\d+)?[:/]([^/]+)/([^/]+?)(?:\.git)?/?$' -- $url)
        if test (count $m) -eq 2
            set -f owner $m[1]
            set -f repo $m[2]
            break
        end
    end
    if test -z "$repo"
        echo "No $forgejo_host remote found in this repository" >&2
        return 1
    end

    # Anonymous request: only succeeds if the repo is publicly visible
    set -f meta (curl -fsS "$forgejo_api/repos/$owner/$repo" | string collect)
    or begin
        echo "Could not fetch $owner/$repo anonymously, it is probably not public" >&2
        return 1
    end
    if test (echo $meta | jq -r '.private or .internal') != 'false'
        echo "$owner/$repo is not public" >&2
        return 1
    end

    set -f html_url (echo $meta | jq -r '.html_url')
    set -f default_branch (echo $meta | jq -r '.default_branch')
    set -f description (echo $meta | jq -r '.description // ""')

    # License check: prefer Forgejo's detection, fall back to parsing the license file
    set -f license (echo $meta | jq -r '(.licenses // []) | join(", ")')
    if test -z "$license"
        set -l license_files (curl -fsS "$forgejo_api/repos/$owner/$repo/contents?ref=$default_branch" | jq -r '.[] | select(.type == "file") | .name' | string match -ri '^(LICEN[CS]E|COPYING|UNLICENSE)([.-].*)?$')
        for file in $license_files
            set -l text (curl -fsS "$forgejo_api/repos/$owner/$repo/raw/"(string escape --style=url -- $file)"?ref=$default_branch" | string collect)
            set -f license (__github-mirror-detect-license "$text")
            and begin
                set -f license "$license ($file)"
                break
            end
        end
    end
    if test -z "$license"
        echo "No recognized FOSS license found in $owner/$repo" >&2
        return 1
    end

    echo "Repository:     $owner/$repo"
    echo "URL:            $html_url"
    echo "Description:    $description"
    echo "Website:        "(echo $meta | jq -r '.website // ""')
    echo "Topics:         "(echo $meta | jq -r '(.topics // []) | join(", ")')
    echo "Language:       "(echo $meta | jq -r '.language // ""')
    echo "License:        $license"
    echo "Default branch: $default_branch"
    echo "Flags:          "(echo $meta | jq -r '[if .fork then "fork" else empty end, if .mirror then "mirror" else empty end, if .archived then "archived" else empty end, if .empty then "empty" else empty end] | join(", ") | if . == "" then "-" else . end')
    echo "Updated:        "(echo $meta | jq -r '.updated_at')
    echo

    set -f default_name "$github_owner/$repo"
    read -f -P "GitHub repository name [$default_name]: " gh_name
    or return 1
    set -f gh_name (string trim -- $gh_name)
    if test -z "$gh_name"
        set -f gh_name $default_name
    else if not string match -q '*/*' -- $gh_name
        set -f gh_name "$github_owner/$gh_name"
    end

    if gh repo view $gh_name >/dev/null 2>&1
        echo "GitHub repository $gh_name already exists" >&2
        return 1
    end

    if test -z "$FORGEJO_TOKEN"
        read -f -s -P "Forgejo API token for $forgejo_host: " FORGEJO_TOKEN
        or return 1
    end

    set -f gh_description "Mirror of $html_url"
    if test -n "$description"
        set -f gh_description "$gh_description - $description"
    end
    set -f gh_description (string sub -l 350 -- $gh_description)

    echo
    echo "Will create public GitHub repository $gh_name"
    echo "  Description: $gh_description"
    echo "and add a push mirror (sync on commit + every 8h) from $owner/$repo"
    read -f -P 'Proceed? [y/N] ' confirm
    or return 1
    if not string match -qi 'y*' -- $confirm
        echo 'Aborted'
        return 1
    end

    gh repo create $gh_name --public --description "$gh_description" --homepage "$html_url" --disable-issues --disable-wiki
    or return 1
    gh repo edit $gh_name --enable-projects=false --enable-discussions=false >/dev/null

    # SSH push mirror: Forgejo generates a keypair and returns the public key
    set -f mirror_body (jq -n \
        --arg addr "ssh://git@github.com/$gh_name.git" \
        '{remote_address: $addr, use_ssh: true, interval: "8h0m0s", sync_on_commit: true}')
    set -f mirror (echo $mirror_body | curl -fsS -X POST \
        -H "Authorization: token $FORGEJO_TOKEN" \
        -H 'Content-Type: application/json' \
        --data @- "$forgejo_api/repos/$owner/$repo/push_mirrors" | string collect)
    or begin
        echo "Failed to create push mirror on $owner/$repo (GitHub repo $gh_name was created)" >&2
        return 1
    end

    set -f public_key (echo $mirror | jq -r '.public_key // ""')
    if test -z "$public_key"
        echo "Forgejo did not return a public key for the push mirror" >&2
        return 1
    end

    # Deploy keys added via the API are tied to the token that added them, so add it through the web UI
    set -f deploy_key_url "https://github.com/$gh_name/settings/keys/new"
    if set -q WAYLAND_DISPLAY; and command -q wl-copy
        echo -n $public_key | wl-copy
    else if command -q xclip
        echo -n $public_key | xclip -selection clipboard
    else
        echo 'No clipboard tool found, copy the key manually' >&2
    end

    echo
    echo 'Add this deploy key to GitHub with "Allow write access" checked (copied to clipboard):'
    echo "  Title: Forgejo push mirror from $html_url"
    echo "  Key:   $public_key"
    echo "  URL:   $deploy_key_url"
    xdg-open $deploy_key_url >/dev/null 2>&1 &
    disown

    read -f -P 'Press enter once the deploy key is added to trigger the initial sync...' dummy
    or return 1

    curl -fsS -X POST -H "Authorization: token $FORGEJO_TOKEN" "$forgejo_api/repos/$owner/$repo/push_mirrors-sync" >/dev/null
    or echo 'Warning: failed to trigger initial mirror sync' >&2

    echo "Done! https://github.com/$gh_name will be kept in sync from $html_url"
end

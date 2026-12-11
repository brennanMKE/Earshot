#!/usr/bin/env zsh
# Push website/ to photon:/var/www/vhosts/earshot.sstools.co/, which serves
# https://earshot.sstools.co/ (target in scripts/website-target.sh).
# User-run, or run with the user's go-ahead each time. Run -n first and read
# the list.
#
# Usage: deploy-website.sh [-n|--dry-run] [--dest <rsync-destination>] [-h]
#   -n, --dry-run   rsync -n: list what would be sent, change nothing
#   --dest DEST     rsync destination instead of the photon target
#
# Never uses rsync --delete: a file removed from website/ must be removed on
# the server by hand. README.md and editor cruft are never sent. Stops if a
# file or folder is not world-readable, which Apache would answer with 403.

set -euo pipefail

SCRIPT_DIR="${0:A:h}"
REPO_ROOT="${SCRIPT_DIR:h}"
SITE_DIR="$REPO_ROOT/website"
source "$SCRIPT_DIR/website-target.sh"

DRY_RUN=0
DEST="$EARSHOT_WEBSITE_HOST:$EARSHOT_WEBSITE_PATH/"

usage() { print -u2 "usage: deploy-website.sh [-n|--dry-run] [--dest <rsync-destination>] [-h]"; }

while (( $# )); do
    case "$1" in
        -n|--dry-run) DRY_RUN=1 ;;
        --dest)
            if (( $# < 2 )) || [[ -z "$2" ]]; then usage; exit 2; fi
            DEST="$2"; shift ;;
        -h|--help)
            sed -n '2,/^set -euo/p' "$0" | sed '/^set -euo/d' | sed 's/^# \{0,1\}//'
            exit 0 ;;
        *) print -u2 "deploy-website: unknown argument $1"; usage; exit 2 ;;
    esac
    shift
done

if [[ ! -f "$SITE_DIR/index.html" ]]; then
    print -u2 "error: $SITE_DIR/index.html missing; nothing deployed"
    exit 1
fi

unreadable=$(find "$SITE_DIR" \( -type f ! -perm -004 \) -o \( -type d ! -perm -005 \))
if [[ -n "$unreadable" ]]; then
    print -u2 "error: not world-readable (Apache would return 403); chmod 644 files, 755 folders:"
    print -u2 "$unreadable"
    exit 1
fi

print "==> Deploying website to $DEST"
(( DRY_RUN )) && print "    DRY RUN (rsync -n): nothing is changed"

# rsync creates files but not the leaf directory; fail loudly on a mistyped path.
if [[ "$DEST" == *:* ]]; then
    dest_host="${DEST%%:*}"
    dest_path="${DEST#*:}"
    if ! ssh "$dest_host" "test -d \"$dest_path\""; then
        print -u2 "error: remote directory $dest_path does not exist on $dest_host"
        exit 1
    fi
elif [[ ! -d "$DEST" ]]; then
    print -u2 "error: directory $DEST does not exist"
    exit 1
fi

dry_flag=()
(( DRY_RUN )) && dry_flag=(-n)

rsync -rltvz --perms "${dry_flag[@]}" \
    --exclude=README.md --exclude='.DS_Store' --exclude='*.swp' --exclude='*.bak' \
    "$SITE_DIR/" "$DEST"

if (( DRY_RUN )); then
    print "==> Dry run only. Read the list: no README.md, nothing unexpected."
else
    print "==> Done. Run the post-deploy checks in website/README.md."
fi

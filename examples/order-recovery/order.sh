#!/bin/bash
# smoke.sh supplies the temporary directory, binary and loopback address.
set -euo pipefail
cd "${1:?Run bash examples/order-recovery/smoke.sh}"
bin=$2
export BONITO_URL="$3" BONITO_DRIVE=Print
fail() { echo "$*" >&2; exit 1; }

token() { "$bin" token create --drive Print --label "$1" --json | jq -er .secret; }
ann_token=$(token Ann)
bo_token=$(token Bo)
[[ $ann_token != "$bo_token" ]] || fail "Expected two writers."
ann() { BONITO_HOME="$PWD/ann" BONITO_TOKEN="$ann_token" "$bin" "$@"; }
bo()  { BONITO_HOME="$PWD/bo"  BONITO_TOKEN="$bo_token"  "$bin" "$@"; }

# Bo starts a local edit. Keep the ID and revision from this very download.
printf 'order: 1187\nquantity: 400\npaper: matte\nfinish: none\n' > original.txt
ann put original.txt order.txt
bo get --json order.txt local.txt > read.json
id=$(jq -er .id read.json)
base=$(jq -er .rev read.json)
sed 's/^finish: none$/finish: foil/' local.txt > foil.txt
echo "Bo wants foil on $id, revision $base."

# Ann moves the order and gives its old name to an identical template.
ann mv order.txt print-order.txt
ann put original.txt order.txt
template=$(ann cat --json order.txt)
[[ $(jq -r .id <<<"$template") != "$id" ]] || fail "The template needs its own ID."
quantity=$(ann edit print-order.txt --file-id "$id" --json \
    --old $'\nquantity: 400\n' --new $'\nquantity: 1400\n' | jq -er .entry.rev)
echo "Ann changed 400 to 1400 in commit $quantity."

# All of Bo's uploads use the original ID and revision.
save() { bo put --file-id "$id" --base "$base" --on-conflict merge "$@"; }
refused() {
    local code=0
    save "$@" 2>&1 || code=$?
    [[ $code == 4 ]] || fail "Expected a conflict, got exit $code."
}

echo "Bo tries the old name."
refused foil.txt order.txt
current=$(bo cat --json print-order.txt)
[[ $(jq -r .id <<<"$current") == "$id" ]] || fail "Wrong order at the new path."

echo "What if Bo also changed 400 to 900?"
sed 's/^quantity: 400$/quantity: 900/' local.txt > other.txt
refused other.txt print-order.txt
[[ $(bo cat --json print-order.txt) == "$current" ]] || fail "The refused edit changed the order."

echo "Bo retries just the foil edit with the original revision."
save foil.txt print-order.txt
merged=$(ann cat --json print-order.txt)
sed 's/^quantity: 400$/quantity: 1400/' foil.txt > expected.txt
jq -j .content <<<"$merged" | cmp - expected.txt
jq -r .content <<<"$merged"

echo "Ann checks the quantity change before undoing it."
ann diff --commit "$quantity" | sed -n '/^@@/,$p'
ann undo --dry-run --json "$quantity" > undo.json
jq -er --arg id "$id" '
    select(.commits == [] and .left == [] and [.done[].id] == [$id]) |
    "The undo preview changes only \(.done[0].path)."
' undo.json || fail "The preview did not select just the order."
[[ $(ann cat --json print-order.txt) == "$merged" ]] || fail "The preview changed the order."
undo=$(ann undo --apply-review undo.json --json | jq -er '.commits[0]')
echo "Saved undo as commit $undo."

# The original keeps its ID. The template keeps even its revision.
final=$(bo cat --json print-order.txt)
[[ $(jq -r .id <<<"$final") == "$id" ]] || fail "The order ID changed."
[[ $(bo cat --json order.txt) == "$template" ]] || fail "The template changed."
jq -j .content <<<"$final" | cmp - foil.txt
jq -j .content <<<"$template" | cmp - original.txt
bo ls --json | jq -ers 'select(length == 2) | .[] | "\(.path)  \(.id)  rev \(.rev)"'
echo "Verified the unchanged template (400, no foil) and the recovered order."
jq -j .content <<<"$final"

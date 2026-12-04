#!/usr/bin/env bash
# Checks turnip's open OpenSpec changes, and shows what they do to the
# specs. Run from the repository's root, as make openspec-check and make
# spec-diff do:
#
#   tools/openspec.sh check
#   tools/openspec.sh diff [--markdown] [change...]
#
# What OpenSpec knows comes from its CLI: task counts, parsed deltas,
# validation and archiving. The one thing it has no notion of, the order
# between open changes, comes from the roadmap's "Depends on" column.
set -euo pipefail
shopt -s inherit_errexit nullglob

# The OpenSpec CLI, at the version AGENTS.md names.
openspec() { npx -y @fission-ai/openspec@1.14.0 "$@"; }

roadmap=openspec/roadmap.md
scratch=
markdown=false
trap '[[ -z $scratch ]] || rm -rf "$scratch"' EXIT

fail() {
	printf 'openspec: %s\n' "$@" >&2
	exit 1
}

# roadmap_pairs prints, for each open change's row on the roadmap, the
# pair "name name", then "dependency name" for each change its "Depends
# on" column names: tsort's input.
roadmap_pairs() {
	awk -F'|' '/^[|] \[`[a-z0-9-]+`\][(]changes\// {
		match($2, /`[a-z0-9-]+`/)
		name = substr($2, RSTART + 1, RLENGTH - 2)
		print name, name
		deps = $4
		while (match(deps, /`[a-z0-9-]+`/)) {
			print substr(deps, RSTART + 1, RLENGTH - 2), name
			deps = substr(deps, RSTART + RLENGTH)
		}
	}' "$roadmap"
}

# with_specs prints the open changes that have spec deltas.
with_specs() {
	local d
	for d in openspec/changes/*/specs; do
		basename "$(dirname "$d")"
	done
}

# archive_order prints the open changes with spec deltas, each after
# every change it depends on.
archive_order() {
	local sorted
	sorted=$({ roadmap_pairs; with_specs | awk '{ print $1, $1 }'; } | tsort) ||
		fail "the roadmap's \"Depends on\" column has a cycle"
	grep -Fx -f <(with_specs) <<<"$sorted" || true
}

# archive archives change $1 in the scratch copy, failing with OpenSpec's
# output.
archive() {
	(cd "$scratch" && openspec archive "$1" -y >archive.log 2>&1) || {
		cat "$scratch/archive.log" >&2
		fail "archiving $1 on a scratch copy, in the order $(archive_order | paste -sd' '), failed"
	}
}

check() {
	local c listed problems=()
	for c in $(with_specs); do
		openspec validate "$c" --strict
	done

	# A change whose tasks are all checked is done: the pull request that
	# finished it archives it.
	listed=$(openspec list --json)
	for c in $(jq -r '.changes[] | select(.totalTasks > 0 and .completedTasks == .totalTasks) | .name' <<<"$listed"); do
		problems+=("$c: every task is checked, so the change is done; archive it in the pull request that finished it (openspec archive $c)")
	done

	# Every open change has a row on the roadmap, where its order is
	# declared.
	for c in $(jq -r '.changes[].name' <<<"$listed" | sort | comm -23 - <(roadmap_pairs | awk '$1 == $2 { print $1 }' | sort)); do
		problems+=("$c: not on the roadmap; add it to the open changes in $roadmap")
	done

	# Two open changes that touch one requirement are archived in an order
	# that decides whose text survives, so one names the other in its
	# "Depends on" column.
	local touched deps spec req a b
	touched=$(for c in $(with_specs); do
		openspec show "$c" --json --deltas-only | jq -r --arg c "$c" '.deltas[] | .spec as $s
			| (if .rename then .rename.from, .rename.to else .requirement.name end)
			| [$s, ., $c] | @tsv'
	done | sort -u)
	deps=$(roadmap_pairs | awk '$1 != $2')
	while IFS=$'\t' read -r spec req a b; do
		grep -qxF -e "$a $b" -e "$b $a" <<<"$deps" ||
			problems+=("$a and $b both change $spec \"$req\"; name one in the other's \"Depends on\" column on the roadmap, and write the later one's delta on the earlier one's text")
	done < <(awk -F'\t' '{ k = $1 FS $2; for (i = 1; i <= n[k]; i++) print k FS seen[k, i] FS $3; seen[k, ++n[k]] = $3 }' <<<"$touched")

	((${#problems[@]} == 0)) || fail "${problems[@]}"

	local order
	order=$(archive_order)
	scratch=$(mktemp -d "${TMPDIR:-/tmp}/openspec.XXXXXX")
	cp -R openspec "$scratch/"
	for c in $order; do
		archive "$c"
	done
	echo "openspec: $(wc -w <<<"$order" | tr -d ' ') open change(s) with specs validate and archive in order: $(paste -sd, <<<"$order" | sed 's/,/, /g')"
}

# print_diff prints, word by word, what archiving change $1 did to each
# capability's spec: the specs before it ($scratch/base) against after.
print_diff() {
	local cap before after body
	if $markdown; then printf '## Change %s\n\n' "$1"; else printf '=== %s\n\n' "$1"; fi
	for cap in $({ ls "$scratch/base"; ls "$scratch/openspec/specs"; } | sort -u); do
		before=$scratch/base/$cap/spec.md
		after=$scratch/openspec/specs/$cap/spec.md
		[[ -f $before ]] || before=/dev/null
		[[ -f $after ]] || after=/dev/null
		# git diff exits 1 when the files differ. Its header is dropped, and
		# each hunk's "@@" line becomes an ellipsis.
		body=$(git diff --no-index --no-color --word-diff=plain -- "$before" "$after" |
			sed -e '/^@@/,$!d' -e 's/^@@ .* @@.*$/…/') || true
		[[ -n $body ]] || continue
		if $markdown; then
			# Four backticks, so a code block in a spec cannot close it.
			printf '### %s\n\n%s\n%s\n%s\n\n' "$cap" '````' "$body" '````'
		else
			printf -- '--- %s\n%s\n\n' "$cap" "$body"
		fi
	done
}

diff_changes() {
	if [[ ${1:-} == --markdown ]]; then
		markdown=true
		shift
	fi
	local order c left wanted=("$@")
	order=$(archive_order)
	[[ -n $order ]] || return 0
	((${#wanted[@]} > 0)) || mapfile -t wanted <<<"$order"
	for c in "${wanted[@]}"; do
		grep -qxF "$c" <<<"$order" || fail "no open change with spec deltas named $c"
	done

	# Every change is archived in order, so each one's diff is against the
	# specs as the changes before it leave them: the main specs, or the
	# open changes it builds on.
	scratch=$(mktemp -d "${TMPDIR:-/tmp}/openspec.XXXXXX")
	cp -R openspec "$scratch/"
	left=${#wanted[@]}
	for c in $order; do
		rm -rf "$scratch/base"
		cp -R "$scratch/openspec/specs" "$scratch/base"
		archive "$c"
		if printf '%s\n' "${wanted[@]}" | grep -qxF "$c"; then
			print_diff "$c"
			((--left > 0)) || break
		fi
	done
}

case ${1:-} in
check) check ;;
diff)
	shift
	diff_changes "$@"
	;;
*)
	echo "usage: tools/openspec.sh check | diff [--markdown] [change...]" >&2
	exit 2
	;;
esac

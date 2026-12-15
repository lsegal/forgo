#!/bin/bash
# Runs bench/nogcopt's gc build and every gcshape workload under each
# variant, interleaved round by round, and appends one line per run to $OUT.
# Summarize with: python3 gcshape/summarize.py "$OUT"
#
# base, P1 and P2 (GOMAXPROCS=1, 2) need nothing else. The runtime variants
# (noidle, idle1, assist16k, assist256k) need experiments.patch applied to
# the toolchain first; see README.md.
set -uo pipefail
ROUNDS=${ROUNDS:-5}
OUT=${OUT:-/tmp/gcshape-sweep.txt}
VARIANTS=${VARIANTS:-base P1 P2}
cd "$(dirname "$0")/.."
TMP=$(mktemp -d)
forgo build -o "$TMP/nogcopt" ./nogcopt
forgo build -o "$TMP/gcshape" ./gcshape
run() { # variant label cmd...
  local v=$1; shift; local label=$1; shift
  local env=(FORGOGCEXP=)
  case $v in
    P1) env=(GOMAXPROCS=1);; P2) env=(GOMAXPROCS=2);;
    base) ;; *) env=(FORGOGCEXP=$v);;
  esac
  local o
  rm -f $TMP/trace.txt
  o=$(env "${env[@]}" GODEBUG=gctrace=1 "$@" 2>$TMP/trace.txt)
  local tr
  tr=$(python3 - $TMP/trace.txt <<'PY'
import re,sys
a=b=c=0.0;n=0
for l in open(sys.argv[1]):
    m=re.search(r'([\d.]+)\+([\d.]+)/([\d.]+)/([\d.]+)\+([\d.]+) ms cpu',l)
    if m: a+=float(m.group(2));b+=float(m.group(3));c+=float(m.group(4));n+=1
print(f"tr_assist={a:.1f} tr_bg={b:.1f} tr_idle={c:.1f} tr_n={n}")
PY
)
  echo "R=$r V=$v L=$label $o $tr" | tee -a "$OUT"
}
for r in $(seq 1 "$ROUNDS"); do
  for w in binarytrees rbtree deriv wordfreq mandeltree chunks trie; do
    for v in $VARIANTS; do run $v "opt-$w" $TMP/nogcopt -gc -w $w -scale 4; done
  done
  for spec in "parse 1 6" "json 1 2" "maps 1 1" "parse 16 6" "json 16 2" "maps 16 1" "http 32 1"; do
    set -- $spec
    for v in $VARIANTS; do run $v "$1-g$2" $TMP/gcshape -w $1 -g $2 -n $3; done
  done
done

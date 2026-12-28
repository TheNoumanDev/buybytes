#!/bin/sh
# Renders README screenshots from a made-up machine (never your real files).
# Needs freeze: go install github.com/charmbracelet/freeze@v0.2.2
# usage: scripts/screenshot.sh <list|scan|scanning|done> <outdir>
# freeze waits on stdin unless it is empty; as a backstop each try is killed after 8s.
s=$1; S=$2
./buybytes demo-screen "$s" > "$S/$s.ansi" || exit 1
for try in 1 2 3 4 5; do
  perl -e 'my $p=fork; if(!$p){exec @ARGV; exit 1} $SIG{ALRM}=sub{kill 9,$p}; alarm 8; waitpid $p,0; exit($? ? 1 : 0)' \
    "$HOME/go/bin/freeze" --execute "cat $S/$s.ansi" -o "$S/$s.new.png" --window -b "#16161e" -p 20,24 -m 24 -r 10 \
    --font.size 14 --line-height 1.3 </dev/null >/dev/null 2>&1 && break
  echo "retry $s"
done
[ -s "$S/$s.new.png" ] || { echo "failed $s"; exit 1; }
mv "$S/$s.new.png" "$S/$s.png" && sips -Z 1800 "$S/$s.png" >/dev/null && echo "ok $s"

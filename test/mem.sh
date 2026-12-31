#!/bin/sh
# Runs inside the test virtual machine: mem.sh sample | now LABEL | report
log=/root/mem.log
rss() { for p in $(pgrep -f "$1"); do awk '/^VmRSS/{print $2}' "/proc/$p/status" 2>/dev/null; done | awk '{s+=$1} END {print int(s/1024)}'; }
avail() { awk '/^MemAvailable/{print int($2/1024)}' /proc/meminfo; }
case $1 in
sample)
    while :; do
        echo "$(date +%T) $(avail) $(rss '^/usr/local/bin/xnas core') $(rss '^/usr/local/bin/xnas web') $(ps -eo rss=,comm= --sort=-rss | head -1 | awk '{print $2 "=" int($1/1024)}')" >> $log
        sleep 1
    done ;;
now)
    total=$(awk '/^MemTotal/{print int($2/1024)}' /proc/meminfo)
    echo "== $2: $((total - $(avail))) MB used of $total MB; xnas core $(rss '^/usr/local/bin/xnas core') MB, web $(rss '^/usr/local/bin/xnas web') MB"
    ps -eo rss=,comm= | awk '{a[$2]+=$1} END {for (c in a) if (a[c] > 6000) printf "   %s %d MB\n", c, a[c]/1024}' | sort -k2 -rn | head -8 ;;
report)
    echo "== Highest during the test: xnas core $(sort -k3 -rn $log | awk 'NR==1{print $3}') MB, web $(sort -k4 -rn $log | awk 'NR==1{print $4}') MB"
    echo "== Least memory available (time, MB available, core, web, largest process):"
    sort -k2 -n $log | head -5
    echo "== Processes killed for lack of memory: $(journalctl -k -b all --no-pager | grep -ci 'out of memory')"
    awk '/^SwapTotal/{print "== Swap: " int($2/1024) " MB"}' /proc/meminfo ;;
esac

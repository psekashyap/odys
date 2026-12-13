#!/usr/bin/env bash
# ODYS host hold protocol: exit 0 only when NO hold file exists; exit 9 (and name the file) if ANY exists.
# Replaces ad hoc forms such as `ls A B && break`, which only fire when every file exists.
# Hold files: HOLD_FILES, colon-separated; default ~/odys-work/completion/LIVE-HOLD:~/factory-store/STOP.
HOLD_FILES=${HOLD_FILES:-$HOME/odys-work/completion/LIVE-HOLD:$HOME/factory-store/STOP}
IFS=:
for f in $HOLD_FILES; do
  if [ -n "$f" ] && [ -e "$f" ]; then echo "HOLD $f"; exit 9; fi
done
exit 0

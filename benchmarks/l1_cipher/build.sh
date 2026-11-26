#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
gcc -O2 -fno-pie -no-pie -Wall -Wextra -o l1_cipher cipher.c
cp l1_cipher l1_cipher.unstripped
strip --strip-all l1_cipher
echo "Built stripped ELF: $(file l1_cipher)"

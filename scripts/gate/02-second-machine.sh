#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="one pasted command joins and mounts"
need 2 "$T" serve invite join mount
gate_test 2 "$T" TestSecondMachine 10m

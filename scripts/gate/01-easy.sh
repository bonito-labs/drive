#!/bin/bash
. "$(dirname "$0")/lib.sh"
T="clean machine to a mounted drive with one agent: at most 3 commands and 2 minutes"
need 1 "$T" up mount connect mcp
gate_test 1 "$T" TestEasy 15m

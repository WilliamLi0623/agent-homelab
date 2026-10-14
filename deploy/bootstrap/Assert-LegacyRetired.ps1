# Legacy V2 bootstrap is retired and frozen. This file is dot-sourced as the
# first executable statement of every legacy entry point under
# deploy/bootstrap/ and refuses to run unconditionally. It takes no
# parameters and reads no state, so no switch or retained readiness flag can
# bypass it. The original script bodies are preserved below their guard lines
# as archival source only.
throw "Legacy V2 bootstrap is retired and frozen and refuses to run."

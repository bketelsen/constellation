# Runner and sidecar

Living document. Contracts: [schema/README.md](../../schema/README.md).

## Overview

The runner starts one sidecar process per task. The sidecar runs the agent
session and asks the runner before each tool call. They speak the sidecar
protocol, newline-delimited JSON-RPC on stdio.

Only the contract exists so far: both programs are skeletons. The pull request
that implements them fills in this document.

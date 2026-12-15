// The pi sidecar: one process per task, speaking the sidecar protocol
// (schema/sidecar.schema.json) as newline-delimited JSON-RPC on stdio.
// Skeleton only; the protocol is implemented in a later slice.
import type { InitializeResult } from "@constellation/schema/sidecar";

export const protocolVersion: InitializeResult["protocolVersion"] = 1;

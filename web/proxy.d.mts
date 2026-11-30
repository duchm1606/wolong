import type { IncomingMessage, ServerResponse } from "node:http";

export function resolveApiTarget(value?: string): URL;
export function createProxyHandler(options: { target: URL; upstreamTimeoutMs?: number }): (req: IncomingMessage, res: ServerResponse) => void;

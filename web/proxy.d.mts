import type { IncomingMessage, ServerResponse } from "node:http";

export const AUTH_MODE_PATH: string;
export function resolveApiTarget(value?: string): URL;
export function resolveOperatorToken(env?: Record<string, string | undefined>): string | null;
export function refuseAutoAuth(req: IncomingMessage, extraHosts?: string[]): { code: string; message: string } | null;
export function sendAuthMode(res: ServerResponse, token: string | null): void;
export function createProxyHandler(options: { target: URL; upstreamTimeoutMs?: number; token?: string | null; allowHosts?: string[] }): (req: IncomingMessage, res: ServerResponse) => void;

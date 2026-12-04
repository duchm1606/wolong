import type { Server } from "node:http";

export const DEFAULT_PORT: number;
export function createAppServer(options: { distDir?: string; api?: string; token?: string | null; allowHosts?: string[] }): Server;

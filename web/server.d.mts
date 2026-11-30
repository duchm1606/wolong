import type { Server } from "node:http";

export function createAppServer(options: { distDir?: string; api?: string }): Server;

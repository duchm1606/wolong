import type {
  HealthResponse,
  HostCommand,
  HostCommandResult,
  ResolveOutcome,
  SeatsParams,
  SeatsResponse,
  StatsResponse,
  TailView,
  TaskCommand,
  TaskCommandResult,
  ViewDoc,
} from "./types";

/** Error from the Operator API (or the network). status 0 means no HTTP response was received. */
export class ApiError extends Error {
  readonly status: number;
  readonly kind: string;
  readonly code: string;
  /** Present on 409 decision_closed: the server's closed-decision outcome (includes `reply`). */
  readonly outcome?: Partial<ResolveOutcome>;

  constructor(init: { status: number; kind?: string; code?: string; message: string; outcome?: Partial<ResolveOutcome> }) {
    super(init.message);
    this.name = "ApiError";
    this.status = init.status;
    this.kind = init.kind ?? "";
    this.code = init.code ?? "";
    this.outcome = init.outcome;
  }

  get isAuth(): boolean {
    return this.status === 401 || this.status === 403;
  }

  /** True only when the credential itself cannot use this API, not when it lacks authority over one resource. */
  get isCredentialAuth(): boolean {
    return this.status === 401 || (this.status === 403 && (this.code === "unknown_principal" || this.code === "wrong_credential_type"));
  }
}

export type ViewResult = { status: "ok"; doc: ViewDoc; etag: string } | { status: "not_modified"; etag: string };

export interface StatsParams {
  project?: string;
  since?: number;
  until?: number;
}

export interface ClientOptions {
  /** Operator bearer token. Sent only as `Authorization: Bearer`, never in a URL. */
  token: string;
  /** Origin prefix; "" (default) = same-origin, reached through the /v1 reverse proxy. */
  baseUrl?: string;
  fetchImpl?: typeof fetch;
  /** Called once when any endpoint rejects the credential itself (401, or credential-level 403). */
  onAuthError?: (err: ApiError) => void;
}

/** ETags are unquoted on the wire, but tolerate quotes and weak validators. */
export function normalizeEtag(value: string | null | undefined): string {
  return (value ?? "").trim().replace(/^W\//, "").replace(/^"(.*)"$/, "$1");
}

async function toApiError(res: Response): Promise<ApiError> {
  let body: unknown;
  try {
    body = await res.json();
  } catch {
    body = undefined;
  }
  const b = (body ?? {}) as { error?: { kind?: string; code?: string; message?: string }; outcome?: Partial<ResolveOutcome> };
  return new ApiError({
    status: res.status,
    kind: b.error?.kind,
    code: b.error?.code,
    message: b.error?.message || `HTTP ${res.status}`,
    outcome: b.outcome,
  });
}

export class WolongClient {
  readonly baseUrl: string;
  private readonly token: string;
  private readonly fetchImpl: typeof fetch;
  private readonly onAuthError?: (err: ApiError) => void;
  private authErrorReported = false;

  constructor(opts: ClientOptions) {
    this.token = opts.token;
    this.baseUrl = (opts.baseUrl ?? "").replace(/\/+$/, "");
    this.fetchImpl = opts.fetchImpl ?? ((...a) => fetch(...a));
    this.onAuthError = opts.onAuthError;
  }

  private reportAuthError(err: ApiError) {
    if (!err.isCredentialAuth || this.authErrorReported) return;
    this.authErrorReported = true;
    this.onAuthError?.(err);
  }

  async responseError(res: Response): Promise<ApiError> {
    const err = await toApiError(res);
    this.reportAuthError(err);
    return err;
  }

  /** Raw request with the bearer header. Network failures become ApiError(status 0). */
  async request(path: string, init: RequestInit & { auth?: boolean } = {}): Promise<Response> {
    const { auth = true, headers, ...rest } = init;
    const h = new Headers(headers);
    if (auth) h.set("Authorization", `Bearer ${this.token}`);
    try {
      return await this.fetchImpl(this.baseUrl + path, { ...rest, headers: h, cache: "no-store" });
    } catch (e) {
      if (e instanceof DOMException && e.name === "AbortError") throw e;
      if (rest.signal?.aborted) throw e;
      throw new ApiError({ status: 0, code: "network", message: e instanceof Error ? e.message : "network error" });
    }
  }

  private async json<T>(path: string, init: RequestInit & { auth?: boolean } = {}): Promise<T> {
    const res = await this.request(path, init);
    if (!res.ok) throw await this.responseError(res);
    return (await res.json()) as T;
  }

  /** Unauthenticated liveness probe. */
  health(signal?: AbortSignal): Promise<HealthResponse> {
    return this.json<HealthResponse>("/v1/health", { auth: false, signal });
  }

  /** GET /v1/view. With `etag`, sends If-None-Match and returns not_modified on 304 (callers keep their state). */
  async getView(opts: { etag?: string; signal?: AbortSignal } = {}): Promise<ViewResult> {
    const headers: Record<string, string> = {};
    if (opts.etag) headers["If-None-Match"] = opts.etag;
    const res = await this.request("/v1/view", { headers, signal: opts.signal });
    if (res.status === 304) return { status: "not_modified", etag: normalizeEtag(res.headers.get("ETag")) || (opts.etag ?? "") };
    if (!res.ok) throw await this.responseError(res);
    const doc = (await res.json()) as ViewDoc;
    return { status: "ok", doc, etag: normalizeEtag(res.headers.get("ETag")) || doc.snapshotEtag };
  }

  getStats(params: StatsParams = {}, signal?: AbortSignal): Promise<StatsResponse> {
    const q = new URLSearchParams();
    if (params.project) q.set("project", params.project);
    if (params.since !== undefined) q.set("since", String(params.since));
    if (params.until !== undefined) q.set("until", String(params.until));
    const qs = q.toString();
    return this.json<StatsResponse>(`/v1/stats${qs ? `?${qs}` : ""}`, { signal });
  }

  /** GET /v1/seats. A daemon older than M12 answers 404: callers show that the roster is not served, not an empty one. */
  getSeats(params: SeatsParams = {}, signal?: AbortSignal): Promise<SeatsResponse> {
    const q = new URLSearchParams();
    if (params.project) q.set("project", params.project);
    if (params.host) q.set("host", params.host);
    if (params.task) q.set("task", params.task);
    if (params.state && params.state !== "all") q.set("state", params.state);
    if (params.since !== undefined) q.set("since", String(params.since));
    if (params.limit !== undefined) q.set("limit", String(params.limit));
    if (params.cursor) q.set("cursor", params.cursor);
    const qs = q.toString();
    return this.json<SeatsResponse>(`/v1/seats${qs ? `?${qs}` : ""}`, { signal });
  }

  getTail(taskId: string, opts: { seat?: string; afterSeq?: number } = {}, signal?: AbortSignal): Promise<TailView> {
    const q = new URLSearchParams();
    if (opts.seat) q.set("seat", opts.seat);
    if (opts.afterSeq !== undefined && opts.afterSeq > 0) q.set("afterSeq", String(opts.afterSeq));
    const qs = q.toString();
    return this.json<TailView>(`/v1/tasks/${encodeURIComponent(taskId)}/tail${qs ? `?${qs}` : ""}`, { signal });
  }

  private post<T>(path: string, body: unknown): Promise<T> {
    return this.json<T>(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  }

  /** Body is exactly {expectedDecisionRevision, choiceId}; the server rejects unknown keys. */
  resolveDecision(decisionId: string, expectedDecisionRevision: number, choiceId: string): Promise<ResolveOutcome> {
    return this.post(`/v1/decisions/${encodeURIComponent(decisionId)}/resolve`, { expectedDecisionRevision, choiceId });
  }

  /** Body is exactly {command}; no reason field exists for task commands. */
  taskCommand(taskId: string, command: TaskCommand): Promise<TaskCommandResult> {
    return this.post(`/v1/tasks/${encodeURIComponent(taskId)}/commands`, { command });
  }

  /** Body is exactly {command, reason}. */
  hostCommand(hostId: string, command: HostCommand, reason: string): Promise<HostCommandResult> {
    return this.post(`/v1/hosts/${encodeURIComponent(hostId)}/commands`, { command, reason });
  }
}

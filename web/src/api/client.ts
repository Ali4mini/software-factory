export const OPERATOR_TOKEN_STORAGE_KEY = "factory_operator_token";

export interface Principal {
  actor_type: string;
  actor_id: string;
  role: string;
}

export interface WebAuthnStatusResponse {
  enabled: boolean;
  has_credentials: boolean;
}

export interface WebAuthnCredentialInfo {
  id: string;
  actor_id: string;
  label: string;
  transports: string[];
  backup_eligible: boolean;
  backup_state: boolean;
  created_at: string;
  last_used_at?: string;
}

export interface WebAuthnCredentialsResponse {
  credentials: WebAuthnCredentialInfo[];
}

export interface WebAuthnBeginResponse {
  challenge_id: string;
  options: Record<string, unknown>;
}

export interface WebAuthnRegisterBeginRequest {
  label?: string;
  authenticator_attachment?: "platform" | "cross-platform";
}

export interface WebAuthnRegisterFinishRequest {
  challenge_id: string;
  label?: string;
  credential: Record<string, unknown>;
}

export interface WebAuthnLoginBeginRequest {
  actor_id?: string;
}

export interface WebAuthnLoginFinishRequest {
  challenge_id: string;
  credential: Record<string, unknown>;
}

export interface WebAuthnLoginFinishResponse {
  principal: Principal;
}

export interface SQLiteHealth {
  ok: boolean;
  error?: string;
}

export interface PluginHealthStatus {
  ok: boolean;
  detail?: string;
  error?: string;
}

export interface SandboxImageStatus {
  configured: boolean;
  image?: string;
  ready: boolean;
  reason?: string;
  can_build: boolean;
  building?: boolean;
  last_build_error?: string;
}

export interface HealthCapacitySummary {
  agent_active: number;
  agent_limit: number;
  verify_active: number;
  verify_limit: number;
  verify_queued: number;
  waiting_slot: number;
  waiting_model: number;
}

export interface HealthResponse {
  ok: boolean;
  status: string;
  version?: string;
  sandbox_mode?: string;
  sqlite: SQLiteHealth;
  plugins: Record<string, PluginHealthStatus>;
  sandbox_image?: SandboxImageStatus;
  capacity?: HealthCapacitySummary;
}

export interface Run {
  id: string;
  issue_number: number;
  issue_title: string;
  issue_url: string;
  branch: string;
  pr_number?: number;
  pr_url?: string;
  status: string;
  current_step: string;
  current_tier: number;
  attempt_count: number;
  risk_level: string;
  risk_reasons: string[];
  parent_run_id?: string;
  sandbox_mode?: string;
  tokens_in?: number;
  tokens_out?: number;
  estimated_cost_usd?: number;
  created_at: string;
  updated_at: string;
  finished_at?: string | null;
}

export interface Step {
  id: string;
  run_id: string;
  step_name: string;
  tier_index: number;
  round: number;
  status: string;
  harness: string;
  model: string;
  tokens_in: number;
  tokens_out: number;
  estimated_cost_usd: number;
  started_at: string;
  finished_at?: string | null;
  summary_json: string;
}

export interface Artifact {
  id: string;
  run_id: string;
  step_id?: string;
  kind: string;
  content_path: string;
  sha256: string;
  metadata_json: string;
  created_at: string;
}

export interface RawAgentOutput {
  step_name: string;
  harness?: string;
  model?: string;
  exit_code: number;
  timed_out?: boolean;
  duration_ms?: number;
  stdout: string;
  stderr: string;
  parsed_text?: string;
  error?: string;
}

export interface StepSummary {
  summary?: string;
  failure_reason?: string;
  raw_output_artifact_id?: string;
  raw_output_artifact_kind?: string;
  raw_output_artifact_path?: string;
  raw_output_preview?: string;
  truncated?: boolean;
  exit_code?: number;
}

export interface FactoryEvent {
  id: number;
  run_id?: string;
  step_id?: string;
  event_type: string;
  actor_type: string;
  actor_id: string;
  payload_json: string;
  created_at: string;
}

export interface ListRunsParams {
  status?: string;
  risk_level?: string;
  limit?: number;
  offset?: number;
}

export interface ListRunsResponse {
  runs: Run[];
}

export interface RunDetailResponse {
  run: Run;
  steps: Step[];
  artifacts: Artifact[];
}

export interface RunEventsResponse {
  run_id: string;
  events: FactoryEvent[];
}

export interface SubmitRequest {
  title: string;
  body: string;
  labels?: string[];
}

export interface SubmitResponse {
  run_id: string;
  issue_number: number;
  issue_url: string;
}

export interface QueuePauseResponse {
  paused: boolean;
}

export interface TenantCaps {
  backend?: string;
  cpu_limit: string;
  memory_limit: string;
  io_weight: number;
  step_timeout?: string;
}

export interface PreemptionStatus {
  admitting: boolean;
  preempted: boolean;
  reason?: string;
  load_avg_ratio: number;
  free_mem_mb: number;
  active_ci_process?: string;
  active_lock_file?: string;
  healthy_streak: number;
  checked_at: string;
}

export interface CapacityResponse {
  project?: string;
  tenant_caps: TenantCaps;
  active_runs: number;
  active_run_ids: string[];
  agent_active?: number;
  agent_limit?: number;
  verify_active?: number;
  verify_limit?: number;
  verify_queued?: number;
  verify_active_run_ids?: string[];
  verify_queued_run_ids?: string[];
  waiting_slot?: number;
  waiting_model?: number;
  waiting_human?: number;
  queue_paused: boolean;
  preemption: PreemptionStatus;
}

export interface KnobState {
  key: string;
  value: number;
  default: number;
  min: number;
  max: number;
  description: string;
  updated_by?: string;
  updated_at?: string;
}

export interface ListKnobsResponse {
  knobs: KnobState[];
}

export interface ProjectConfig {
  name: string;
  repo: string;
  default_branch: string;
  branch_prefix: string;
  trigger_label: string;
  waiting_label: string;
  risky_label: string;
}

export interface ConcurrencyConfig {
  agent_slots?: number;
  verify_slots?: number;
  max_slots?: number;
}

export interface SandboxConfig {
  mode?: string;
  backend?: string;
  devcontainer_dir: string;
  image?: string;
  toolchains?: string[];
  extra_packages?: string[];
  cpu_limit: string;
  memory_limit: string;
  io_weight: number;
  work_dir: string;
  step_timeout: number | string;
  oauth_mount_path?: string;
}

export interface VerifyCustomCheck {
  name: string;
  command: string;
}

export interface VerifyConfig {
  build?: string;
  test: string;
  lint: string;
  custom?: VerifyCustomCheck[];
}

export interface ModelTier {
  model: string;
  harness?: string;
  reasoning_effort?: string;
}

export interface RoleConfig {
  plugin: string;
  harness?: string;
  tiers?: ModelTier[];
  auto_merge?: boolean;
  merge_method?: string;
}

export interface CrewConfig {
  max_rounds_per_tier: number;
  planner: RoleConfig;
  coder: RoleConfig;
  reviewer: RoleConfig;
  release: RoleConfig;
}

export interface RiskPolicy {
  paths: string[];
  labels: string[];
  max_files_changed: number;
  max_lines_changed: number;
  honor_agent_risk_flag: boolean;
}

export interface RetroConfig {
  enabled: boolean;
  plugin: string;
  harness: string;
  model: string;
  reasoning_effort?: string;
  scan_cron: string;
  pr_cron: string;
  max_prs_per_week: number;
  min_occurrences: number;
  core_repo: string;
}

export interface HarnessCapability {
  id: string;
  label: string;
  available: boolean;
  reason?: string;
  models: string[];
  supports_reasoning_effort: boolean;
  reasoning_efforts?: string[];
}

export interface CapabilitiesResponse {
  harnesses: HarnessCapability[];
}

export interface SubscriptionWindow {
  id: string;
  label: string;
  used_percent: number;
  limit_window_seconds?: number;
  reset_after_seconds?: number;
  reset_at?: number;
}

export interface SubscriptionUsage {
  provider: string;
  label: string;
  plan_type?: string;
  allowed: boolean;
  limit_reached: boolean;
  windows: SubscriptionWindow[];
  fetched_at: string;
  error?: string;
}

export interface SubscriptionUsageResponse {
  subscriptions: SubscriptionUsage[];
}

export interface CleanRerunResponse {
  run_id: string;
  source_run_id: string;
  status: string;
}

export interface LiveLogEntry {
  seq: number;
  run_id: string;
  step_id?: string;
  step_name?: string;
  stream: "stdout" | "stderr" | "system" | string;
  text: string;
  timestamp: string;
}

export interface LiveLogSnapshot {
  run_id: string;
  step_id?: string;
  step_name?: string;
  harness?: string;
  model?: string;
  active: boolean;
  exit_code?: number;
  started_at?: string;
  ended_at?: string;
  entries: LiveLogEntry[];
}

export interface PreemptionConfig {
  enabled: boolean;
  poll_interval: number | string;
  max_load_avg_ratio: number;
  min_free_mem_mb: number;
  ci_process_patterns: string[];
  ci_lock_files: string[];
}

export interface PluginDecl {
  name: string;
  source: string;
  config?: Record<string, unknown>;
}

export interface GitSigningConfig {
  enabled: boolean;
  method?: string;
  key_env?: string;
  key_path?: string;
  sign_tags?: boolean;
}

export interface GitConfig {
  signing?: GitSigningConfig;
}

export interface GitSigningStatus {
  enabled: boolean;
  method?: string;
  sign_tags: boolean;
  key_configured: boolean;
}

export interface ChatConfig {
  enabled?: boolean;
  plugin?: string;
  harness?: string;
  model?: string;
  reasoning_effort?: string;
  harness_args?: string[];
}

export interface FactoryConfig {
  api_version: string;
  project: ProjectConfig;
  git?: GitConfig;
  concurrency?: ConcurrencyConfig;
  sandbox: SandboxConfig;
  verify: VerifyConfig;
  crew: CrewConfig;
  risk_policy: RiskPolicy;
  retro: RetroConfig;
  chat?: ChatConfig;
  preemption: PreemptionConfig;
  plugins: PluginDecl[];
}

export interface GrantedPermissions {
  network?: string[];
  secrets?: string[];
  filesystem?: string;
}

export interface LockedPlugin {
  name: string;
  source: string;
  version: string;
  commit: string;
  image_digest: string;
  manifest_sha256: string;
  api: string;
  granted_permissions: GrantedPermissions;
}

export interface FactoryLockfile {
  api_version: string;
  core_version: string;
  plugins: LockedPlugin[];
}

export interface RuntimePorts {
  bind_addr?: string;
  core_port?: number;
  dashboard_addr?: string;
  dashboard_port?: number;
}

export interface ConfigResponse {
  read_only: boolean;
  editable?: boolean;
  config: FactoryConfig | null;
  lock: FactoryLockfile | null;
  ports?: RuntimePorts;
  git_signing?: GitSigningStatus | null;
  changed_sections?: string[];
  restart_required?: string[];
  sandbox_image?: SandboxImageStatus;
}

export type ConfigUpdatePayload = Partial<Omit<FactoryConfig, "risk_policy">>;

export interface PluginCapability {
  kind: string;
  role?: string;
}

export interface PluginPermissions {
  network?: string[];
  secrets?: string[];
  filesystem?: string;
}

export interface PluginInfo {
  name: string;
  builtin: boolean;
  started: boolean;
  version?: string;
  api?: string;
  source?: string;
  commit?: string;
  image_digest?: string;
  manifest_sha256?: string;
  provides: PluginCapability[];
  hooks: string[];
  permissions: PluginPermissions;
  health: PluginHealthStatus;
}

export interface PluginsResponse {
  plugins: PluginInfo[];
}

export interface WidgetPanel {
  plugin: string;
  title?: string;
  kind?: string;
  data?: unknown;
  error?: string;
}

export interface WidgetsResponse {
  widgets: WidgetPanel[];
}

export interface RetroAction {
  id: string;
  pattern_hash: string;
  occurrences: number;
  action_type: string;
  target_url: string;
  created_at: string;
}

export interface RetroRecentRun {
  run_id: string;
  mode?: string;
  status: string;
  error?: string;
  raw_output_artifact_id?: string;
  created_at: string;
}

export interface RetroStatusResponse {
  enabled: boolean;
  scan_cron: string;
  pr_cron: string;
  core_repo: string;
  max_prs_per_week: number;
  prs_used_last_7d: number;
  cap_remaining: number;
  actions: RetroAction[];
  recent_runs?: RetroRecentRun[];
  running: boolean;
}

export interface RetroCluster {
  pattern_hash: string;
  category: string;
  signature: string;
  occurrences: number;
  run_ids?: string[];
  sample_logs?: string[];
  prefer_deterministic_check?: boolean;
}

export interface RetroFileChange {
  path: string;
  content?: string;
  delete?: boolean;
}

export interface RetroProposal {
  pattern_hash: string;
  action_type: string;
  title: string;
  body: string;
  target_repo: string;
  files?: RetroFileChange[];
  patch?: string;
  summary?: string;
}

export interface RetroActionOutcome {
  pattern_hash: string;
  action_type: string;
  target_repo: string;
  target_url?: string;
  outcome: string;
  error?: string;
}

export interface RetroSummary {
  run_id: string;
  mode: string;
  trigger_actor: string;
  clusters_found: number;
  weekly_pr_cap: number;
  weekly_prs_used: number;
  weekly_prs_remaining: number;
  prs_opened: number;
  project_issues_filed: number;
  core_issues_filed: number;
  downgraded_to_issue: number;
  verify_failures: number;
  skipped_duplicates: number;
  raw_output_artifact_id?: string;
  clusters?: RetroCluster[];
  proposals?: RetroProposal[];
  results?: RetroActionOutcome[];
}

export interface ChatSession {
  id: string;
  title: string;
  actor_id: string;
  harness_session_id?: string;
  created_at: string;
  updated_at: string;
}

export interface ChatCitation {
  kind: "run" | "step" | "event" | "artifact" | "knob" | "issue" | "pr" | string;
  id: string;
  run_id?: string;
  label?: string;
}

export interface ChatMessage {
  id: number;
  session_id: string;
  role: "user" | "assistant" | string;
  content: string;
  citations: ChatCitation[] | null;
  model?: string;
  tokens_in: number;
  tokens_out: number;
  created_at: string;
}

export interface ListChatSessionsResponse {
  sessions: ChatSession[];
}

export interface ChatSessionDetailResponse {
  session: ChatSession;
  messages: ChatMessage[];
}

export interface SendChatMessageCallbacks {
  onUserMessage?: (msg: ChatMessage) => void;
  onDelta?: (text: string) => void;
  onDone?: (msg: ChatMessage) => void;
  onError?: (message: string) => void;
  signal?: AbortSignal;
}

export class APIError extends Error {
  readonly status: number;
  readonly code?: string;
  readonly details?: unknown;

  constructor(
    status: number,
    message: string,
    options?: { code?: string; details?: unknown }
  ) {
    super(message);
    this.name = "APIError";
    this.status = status;
    this.code = options?.code;
    this.details = options?.details;
  }
}

let inMemoryToken: string | null = null;

export function getOperatorToken(): string | null {
  if (inMemoryToken !== null) {
    return inMemoryToken;
  }
  try {
    if (
      typeof window !== "undefined" &&
      window.localStorage &&
      typeof window.localStorage.getItem === "function"
    ) {
      const stored = window.localStorage.getItem(OPERATOR_TOKEN_STORAGE_KEY);
      if (stored && stored.trim() !== "") {
        inMemoryToken = stored.trim();
        return inMemoryToken;
      }
    }
  } catch {
    // Ignore storage access errors in restricted environments.
  }
  return null;
}

export function setOperatorToken(token: string | null): void {
  const clean = token?.trim() ?? "";
  inMemoryToken = clean === "" ? null : clean;
  try {
    if (
      typeof window !== "undefined" &&
      window.localStorage &&
      typeof window.localStorage.setItem === "function" &&
      typeof window.localStorage.removeItem === "function"
    ) {
      if (inMemoryToken === null) {
        window.localStorage.removeItem(OPERATOR_TOKEN_STORAGE_KEY);
      } else {
        window.localStorage.setItem(OPERATOR_TOKEN_STORAGE_KEY, inMemoryToken);
      }
    }
  } catch {
    // Ignore storage access errors in restricted environments.
  }
}

export interface FactoryAPIClientOptions {
  baseUrl?: string;
  token?: string | null;
  getToken?: () => string | null;
  fetchImpl?: typeof fetch;
}

export class FactoryAPIClient {
  private readonly baseUrl: string;
  private readonly staticToken?: string | null;
  private readonly getTokenFn: () => string | null;
  private readonly fetchImpl?: typeof fetch;

  constructor(options: FactoryAPIClientOptions = {}) {
    this.baseUrl = (options.baseUrl ?? "").replace(/\/+$/, "");
    this.staticToken = options.token;
    this.getTokenFn = options.getToken ?? getOperatorToken;
    this.fetchImpl = options.fetchImpl;
  }

  private resolveToken(): string | null {
    if (this.staticToken !== undefined) {
      const clean = this.staticToken?.trim() ?? "";
      return clean === "" ? null : clean;
    }
    return this.getTokenFn();
  }

  private async request<T>(
    path: string,
    init: RequestInit = {},
    responseType: "json" | "text" = "json"
  ): Promise<T> {
    const fetchFn = this.fetchImpl ?? globalThis.fetch;
    const headers: Record<string, string> = {};

    if (init.headers) {
      const incoming = new Headers(init.headers);
      incoming.forEach((value, key) => {
        headers[key] = value;
      });
    }

    const hasHeader = (name: string): boolean => {
      const lower = name.toLowerCase();
      return Object.keys(headers).some((k) => k.toLowerCase() === lower);
    };

    const token = this.resolveToken();
    if (token && !hasHeader("authorization")) {
      headers["Authorization"] = `Bearer ${token}`;
    }

    if (init.body !== undefined && !hasHeader("content-type")) {
      headers["Content-Type"] = "application/json";
    }

    const response = await fetchFn(`${this.baseUrl}${path}`, {
      ...init,
      headers,
      credentials: "include",
    });

    if (!response.ok) {
      throw await parseAPIError(response);
    }

    if (responseType === "text") {
      return (await response.text()) as T;
    }

    const rawText = await response.text();
    if (rawText.trim() === "") {
      return {} as T;
    }
    return JSON.parse(rawText) as T;
  }

  fetchMe(): Promise<Principal> {
    return this.request<Principal>("/api/v1/me");
  }

  fetchHealth(): Promise<HealthResponse> {
    return this.request<HealthResponse>("/api/v1/health");
  }

  fetchRuns(params?: ListRunsParams): Promise<ListRunsResponse> {
    const query = new URLSearchParams();
    if (params?.status) {
      query.set("status", params.status);
    }
    if (params?.risk_level) {
      query.set("risk_level", params.risk_level);
    }
    if (params?.limit !== undefined) {
      query.set("limit", String(params.limit));
    }
    if (params?.offset !== undefined) {
      query.set("offset", String(params.offset));
    }
    const qs = query.toString();
    return this.request<ListRunsResponse>(`/api/v1/runs${qs ? `?${qs}` : ""}`);
  }

  fetchRunDetail(runId: string): Promise<RunDetailResponse> {
    return this.request<RunDetailResponse>(
      `/api/v1/runs/${encodeURIComponent(runId)}`
    );
  }

  fetchRunEvents(runId: string, afterId?: number): Promise<RunEventsResponse> {
    const query =
      afterId !== undefined ? `?after_id=${encodeURIComponent(String(afterId))}` : "";
    return this.request<RunEventsResponse>(
      `/api/v1/runs/${encodeURIComponent(runId)}/events${query}`
    );
  }

  fetchRunArtifact(runId: string, artifactId: string): Promise<string> {
    return this.request<string>(
      `/api/v1/runs/${encodeURIComponent(runId)}/artifacts/${encodeURIComponent(artifactId)}`,
      {},
      "text"
    );
  }

  fetchStepRawOutput(runId: string, stepId: string): Promise<RawAgentOutput> {
    return this.request<RawAgentOutput>(
      `/api/v1/runs/${encodeURIComponent(runId)}/steps/${encodeURIComponent(stepId)}/raw-output`
    );
  }

  getRunArtifactUrl(runId: string, artifactId: string, download = false): string {
    const base = `${this.baseUrl}/api/v1/runs/${encodeURIComponent(runId)}/artifacts/${encodeURIComponent(artifactId)}`;
    return download ? `${base}?download=1` : base;
  }

  cancelRun(runId: string): Promise<Run> {
    return this.request<Run>(
      `/api/v1/runs/${encodeURIComponent(runId)}/cancel`,
      { method: "POST" }
    );
  }

  rerunRun(runId: string, startTier?: number): Promise<Run> {
    const payload = startTier !== undefined ? { start_tier: startTier } : {};
    return this.request<Run>(
      `/api/v1/runs/${encodeURIComponent(runId)}/rerun`,
      {
        method: "POST",
        body: JSON.stringify(payload),
      }
    );
  }

  cleanRerunRun(runId: string): Promise<CleanRerunResponse> {
    return this.request<CleanRerunResponse>(
      `/api/v1/runs/${encodeURIComponent(runId)}/clean-rerun`,
      {
        method: "POST",
      }
    );
  }

  answerGate(runId: string, answer: string): Promise<Run> {
    return this.request<Run>(
      `/api/v1/runs/${encodeURIComponent(runId)}/answer`,
      {
        method: "POST",
        body: JSON.stringify({ answer }),
      }
    );
  }

  submitTask(payload: SubmitRequest): Promise<SubmitResponse> {
    return this.request<SubmitResponse>("/api/v1/submit", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  }

  pauseQueue(): Promise<QueuePauseResponse> {
    return this.request<QueuePauseResponse>("/api/v1/queue/pause", {
      method: "POST",
    });
  }

  resumeQueue(): Promise<QueuePauseResponse> {
    return this.request<QueuePauseResponse>("/api/v1/queue/resume", {
      method: "POST",
    });
  }

  fetchCapacity(): Promise<CapacityResponse> {
    return this.request<CapacityResponse>("/api/v1/capacity");
  }

  fetchKnobs(): Promise<ListKnobsResponse> {
    return this.request<ListKnobsResponse>("/api/v1/knobs");
  }

  updateKnob(key: string, value: number): Promise<KnobState> {
    return this.request<KnobState>(
      `/api/v1/knobs/${encodeURIComponent(key)}`,
      {
        method: "PATCH",
        body: JSON.stringify({ value }),
      }
    );
  }

  fetchConfig(): Promise<ConfigResponse> {
    return this.request<ConfigResponse>("/api/v1/config");
  }

  fetchCapabilities(): Promise<CapabilitiesResponse> {
    return this.request<CapabilitiesResponse>("/api/v1/capabilities");
  }

  fetchSubscriptionUsage(): Promise<SubscriptionUsageResponse> {
    return this.request<SubscriptionUsageResponse>("/api/v1/subscription-usage");
  }

  updateConfig(payload: ConfigUpdatePayload): Promise<ConfigResponse> {
    return this.request<ConfigResponse>("/api/v1/config", {
      method: "PUT",
      body: JSON.stringify(payload),
    });
  }

  fetchSandboxStatus(): Promise<SandboxImageStatus> {
    return this.request<SandboxImageStatus>("/api/v1/sandbox/status");
  }

  buildSandboxImage(): Promise<SandboxImageStatus> {
    return this.request<SandboxImageStatus>("/api/v1/sandbox/build", {
      method: "POST",
    });
  }

  fetchPlugins(): Promise<PluginsResponse> {
    return this.request<PluginsResponse>("/api/v1/plugins");
  }

  fetchWidgets(range?: string): Promise<WidgetsResponse> {
    const qs = range ? `?range=${encodeURIComponent(range)}` : "";
    return this.request<WidgetsResponse>(`/api/v1/widgets${qs}`);
  }

  fetchRetro(): Promise<RetroStatusResponse> {
    return this.request<RetroStatusResponse>("/api/v1/retro");
  }

  triggerRetro(mode?: "scan" | "apply"): Promise<RetroSummary> {
    const payload = mode ? { mode } : {};
    return this.request<RetroSummary>("/api/v1/retro/run", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  }

  logout(): Promise<{ ok: boolean }> {
    return this.request<{ ok: boolean }>("/api/v1/auth/logout", {
      method: "POST",
    });
  }

  fetchWebAuthnStatus(): Promise<WebAuthnStatusResponse> {
    return this.request<WebAuthnStatusResponse>("/api/v1/auth/webauthn/status");
  }

  beginWebAuthnLogin(
    payload?: WebAuthnLoginBeginRequest
  ): Promise<WebAuthnBeginResponse> {
    return this.request<WebAuthnBeginResponse>(
      "/api/v1/auth/webauthn/login/begin",
      {
        method: "POST",
        body: JSON.stringify(payload ?? {}),
      }
    );
  }

  finishWebAuthnLogin(
    payload: WebAuthnLoginFinishRequest
  ): Promise<WebAuthnLoginFinishResponse> {
    return this.request<WebAuthnLoginFinishResponse>(
      "/api/v1/auth/webauthn/login/finish",
      {
        method: "POST",
        body: JSON.stringify(payload),
      }
    );
  }

  fetchWebAuthnCredentials(): Promise<WebAuthnCredentialsResponse> {
    return this.request<WebAuthnCredentialsResponse>(
      "/api/v1/auth/webauthn/credentials"
    );
  }

  beginWebAuthnRegister(
    payload?: WebAuthnRegisterBeginRequest
  ): Promise<WebAuthnBeginResponse> {
    return this.request<WebAuthnBeginResponse>(
      "/api/v1/auth/webauthn/register/begin",
      {
        method: "POST",
        body: JSON.stringify(payload ?? {}),
      }
    );
  }

  finishWebAuthnRegister(
    payload: WebAuthnRegisterFinishRequest
  ): Promise<WebAuthnCredentialInfo> {
    return this.request<WebAuthnCredentialInfo>(
      "/api/v1/auth/webauthn/register/finish",
      {
        method: "POST",
        body: JSON.stringify(payload),
      }
    );
  }

  deleteWebAuthnCredential(id: string): Promise<{ ok: boolean }> {
    return this.request<{ ok: boolean }>(
      `/api/v1/auth/webauthn/credentials/${encodeURIComponent(id)}`,
      { method: "DELETE" }
    );
  }

  listChatSessions(limit?: number): Promise<ListChatSessionsResponse> {
    const qs =
      limit !== undefined ? `?limit=${encodeURIComponent(String(limit))}` : "";
    return this.request<ListChatSessionsResponse>(`/api/v1/chat/sessions${qs}`);
  }

  createChatSession(title?: string): Promise<ChatSession> {
    return this.request<ChatSession>("/api/v1/chat/sessions", {
      method: "POST",
      body: JSON.stringify(title !== undefined ? { title } : {}),
    });
  }

  getChatSessionMessages(
    sessionId: string,
    limit?: number
  ): Promise<ChatSessionDetailResponse> {
    const qs =
      limit !== undefined ? `?limit=${encodeURIComponent(String(limit))}` : "";
    return this.request<ChatSessionDetailResponse>(
      `/api/v1/chat/sessions/${encodeURIComponent(sessionId)}/messages${qs}`
    );
  }

  deleteChatSession(sessionId: string): Promise<void> {
    return this.request<void>(
      `/api/v1/chat/sessions/${encodeURIComponent(sessionId)}`,
      { method: "DELETE" }
    );
  }

  async sendChatMessage(
    sessionId: string,
    content: string,
    callbacks: SendChatMessageCallbacks = {}
  ): Promise<ChatMessage | null> {
    const fetchFn = this.fetchImpl ?? globalThis.fetch;
    const headers: Record<string, string> = {
      "Content-Type": "application/json",
      Accept: "text/event-stream",
    };

    const token = this.resolveToken();
    if (token) {
      headers["Authorization"] = `Bearer ${token}`;
    }

    const response = await fetchFn(
      `${this.baseUrl}/api/v1/chat/sessions/${encodeURIComponent(sessionId)}/messages`,
      {
        method: "POST",
        headers,
        body: JSON.stringify({ content }),
        credentials: "include",
        signal: callbacks.signal,
      }
    );

    if (!response.ok) {
      throw await parseAPIError(response);
    }

    if (!response.body) {
      throw new APIError(500, "Chat stream response body is empty");
    }

    const reader = response.body.getReader();
    const decoder = new TextDecoder("utf-8");
    let buffer = "";
    let doneMessage: ChatMessage | null = null;
    let streamError: string | null = null;

    const dispatchFrame = (rawFrame: string) => {
      const normalized = rawFrame.replace(/\r\n/g, "\n").trim();
      if (!normalized) {
        return;
      }

      let eventName = "message";
      const dataLines: string[] = [];

      for (const line of normalized.split("\n")) {
        if (line.startsWith(":")) {
          continue;
        }
        if (line.startsWith("event:")) {
          eventName = line.slice(6).trim();
        } else if (line.startsWith("data:")) {
          dataLines.push(line.slice(5).trimStart());
        }
      }

      if (dataLines.length === 0) {
        return;
      }

      const rawData = dataLines.join("\n");
      let parsed: unknown;
      try {
        parsed = JSON.parse(rawData);
      } catch {
        return;
      }

      switch (eventName) {
        case "user_message":
          if (parsed && typeof parsed === "object") {
            callbacks.onUserMessage?.(parsed as ChatMessage);
          }
          break;
        case "delta":
          if (
            parsed &&
            typeof parsed === "object" &&
            typeof (parsed as { text?: unknown }).text === "string"
          ) {
            callbacks.onDelta?.((parsed as { text: string }).text);
          }
          break;
        case "done":
          if (parsed && typeof parsed === "object" && "id" in parsed) {
            doneMessage = parsed as ChatMessage;
            callbacks.onDone?.(doneMessage);
          }
          break;
        case "error": {
          const msg =
            parsed &&
            typeof parsed === "object" &&
            typeof (parsed as { error?: unknown }).error === "string"
              ? (parsed as { error: string }).error
              : "Chat streaming failed";
          streamError = msg;
          callbacks.onError?.(msg);
          break;
        }
        default:
          break;
      }
    };

    try {
      while (true) {
        const { value, done } = await reader.read();
        if (done) {
          break;
        }
        buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, "\n");
        let boundary = buffer.indexOf("\n\n");
        while (boundary !== -1) {
          const frame = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          dispatchFrame(frame);
          boundary = buffer.indexOf("\n\n");
        }
      }

      const tail = (buffer + decoder.decode()).replace(/\r\n/g, "\n").trim();
      if (tail) {
        dispatchFrame(tail);
      }
    } finally {
      reader.releaseLock();
    }

    if (streamError !== null) {
      throw new APIError(500, streamError);
    }

    return doneMessage;
  }
}

async function parseAPIError(response: Response): Promise<APIError> {
  const status = response.status;
  const fallback = response.statusText || `HTTP ${status}`;

  try {
    const text = await response.text();
    if (!text.trim()) {
      return new APIError(status, fallback);
    }
    try {
      const parsed = JSON.parse(text) as {
        error?: unknown;
        message?: unknown;
        code?: unknown;
        details?: unknown;
      };
      const message =
        typeof parsed.error === "string" && parsed.error.trim() !== ""
          ? parsed.error
          : typeof parsed.message === "string" && parsed.message.trim() !== ""
            ? parsed.message
            : text;
      const code = typeof parsed.code === "string" ? parsed.code : undefined;
      return new APIError(status, message, {
        code,
        details: parsed.details ?? parsed,
      });
    } catch {
      return new APIError(status, text.trim());
    }
  } catch {
    return new APIError(status, fallback);
  }
}

export const defaultAPIClient = new FactoryAPIClient();

export const fetchMe = () => defaultAPIClient.fetchMe();
export const fetchHealth = () => defaultAPIClient.fetchHealth();
export const fetchRuns = (params?: ListRunsParams) =>
  defaultAPIClient.fetchRuns(params);
export const fetchRunDetail = (runId: string) =>
  defaultAPIClient.fetchRunDetail(runId);
export const fetchRunEvents = (runId: string, afterId?: number) =>
  defaultAPIClient.fetchRunEvents(runId, afterId);
export const fetchRunArtifact = (runId: string, artifactId: string) =>
  defaultAPIClient.fetchRunArtifact(runId, artifactId);
export const fetchStepRawOutput = (runId: string, stepId: string) =>
  defaultAPIClient.fetchStepRawOutput(runId, stepId);
export const getRunArtifactUrl = (
  runId: string,
  artifactId: string,
  download = false
) => defaultAPIClient.getRunArtifactUrl(runId, artifactId, download);
export const cancelRun = (runId: string) => defaultAPIClient.cancelRun(runId);
export const rerunRun = (runId: string, startTier?: number) =>
  defaultAPIClient.rerunRun(runId, startTier);
export const cleanRerunRun = (runId: string) =>
  defaultAPIClient.cleanRerunRun(runId);
export const answerGate = (runId: string, answer: string) =>
  defaultAPIClient.answerGate(runId, answer);
export const submitTask = (payload: SubmitRequest) =>
  defaultAPIClient.submitTask(payload);
export const pauseQueue = () => defaultAPIClient.pauseQueue();
export const resumeQueue = () => defaultAPIClient.resumeQueue();
export const fetchCapacity = () => defaultAPIClient.fetchCapacity();
export const fetchKnobs = () => defaultAPIClient.fetchKnobs();
export const updateKnob = (key: string, value: number) =>
  defaultAPIClient.updateKnob(key, value);
export const fetchConfig = () => defaultAPIClient.fetchConfig();
export const fetchCapabilities = () => defaultAPIClient.fetchCapabilities();
export const fetchSubscriptionUsage = () =>
  defaultAPIClient.fetchSubscriptionUsage();
export const updateConfig = (payload: ConfigUpdatePayload) =>
  defaultAPIClient.updateConfig(payload);
export const fetchSandboxStatus = () => defaultAPIClient.fetchSandboxStatus();
export const buildSandboxImage = () => defaultAPIClient.buildSandboxImage();
export const fetchPlugins = () => defaultAPIClient.fetchPlugins();
export const fetchWidgets = (range?: string) =>
  defaultAPIClient.fetchWidgets(range);
export const fetchRetro = () => defaultAPIClient.fetchRetro();
export const triggerRetro = (mode?: "scan" | "apply") =>
  defaultAPIClient.triggerRetro(mode);
export const logout = () => defaultAPIClient.logout();
export const fetchWebAuthnStatus = () => defaultAPIClient.fetchWebAuthnStatus();
export const beginWebAuthnLogin = (payload?: WebAuthnLoginBeginRequest) =>
  defaultAPIClient.beginWebAuthnLogin(payload);
export const finishWebAuthnLogin = (payload: WebAuthnLoginFinishRequest) =>
  defaultAPIClient.finishWebAuthnLogin(payload);
export const fetchWebAuthnCredentials = () =>
  defaultAPIClient.fetchWebAuthnCredentials();
export const beginWebAuthnRegister = (payload?: WebAuthnRegisterBeginRequest) =>
  defaultAPIClient.beginWebAuthnRegister(payload);
export const finishWebAuthnRegister = (payload: WebAuthnRegisterFinishRequest) =>
  defaultAPIClient.finishWebAuthnRegister(payload);
export const deleteWebAuthnCredential = (id: string) =>
  defaultAPIClient.deleteWebAuthnCredential(id);
export const listChatSessions = (limit?: number) =>
  defaultAPIClient.listChatSessions(limit);
export const createChatSession = (title?: string) =>
  defaultAPIClient.createChatSession(title);
export const getChatSessionMessages = (sessionId: string, limit?: number) =>
  defaultAPIClient.getChatSessionMessages(sessionId, limit);
export const deleteChatSession = (sessionId: string) =>
  defaultAPIClient.deleteChatSession(sessionId);
export const sendChatMessage = (
  sessionId: string,
  content: string,
  callbacks?: SendChatMessageCallbacks
) => defaultAPIClient.sendChatMessage(sessionId, content, callbacks);

export interface GitHubCheckResult {
  ok: boolean;
  status: string;
  message: string;
}

export async function fetchGitHubCheck(): Promise<GitHubCheckResult> {
  const res = await fetch("/api/v1/github/check", { credentials: "include" });
  if (!res.ok) {
    throw new Error(`GitHub check failed: HTTP ${res.status}`);
  }
  return res.json() as Promise<GitHubCheckResult>;
}

export interface LabelsCheckResult {
  ok: boolean;
  missing?: string[];
  error?: string;
}

export async function fetchLabelsCheck(): Promise<LabelsCheckResult> {
  const res = await fetch("/api/v1/github/labels/check", {
    credentials: "include",
  });
  if (!res.ok) {
    throw new Error(`Labels check failed: HTTP ${res.status}`);
  }
  return res.json() as Promise<LabelsCheckResult>;
}

export async function createMissingLabels(): Promise<LabelsCheckResult> {
  const res = await fetch("/api/v1/github/labels/create", {
    method: "POST",
    credentials: "include",
  });
  if (!res.ok) {
    throw new Error(`Create labels failed: HTTP ${res.status}`);
  }
  return res.json() as Promise<LabelsCheckResult>;
}

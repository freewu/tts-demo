export interface Voice {
  id: string;
  name?: string;
  language?: string | null;
  gender?: string | null;
}

export interface RepoFile {
  name: string;
  bytes?: number | null;
}

export interface RepoInfo {
  repo: string;
  exists: boolean;
  reachable: boolean;
  endpoint: string;
  pipeline_tag?: string | null;
  library_name?: string | null;
  tags: string[];
  files: RepoFile[];
  total_bytes: number;
  downloads: number;
  likes: number;
  last_modified?: string | null;
  gated: boolean;
  private: boolean;
  error?: string | null;
}

export interface ProgressBytes {
  done: number;
  total: number;
  files_done: number;
  files_total: number;
}

export interface ProgressState {
  stage: string;
  percent?: number | null;
  message?: string | null;
  bytes?: ProgressBytes | null;
  updated_at: number;
}

export interface WeightsStatus {
  state: "missing" | "partial" | "downloading" | "ready" | string;
  downloaded_bytes: number;
  total_bytes: number;
  files_done: number;
  files_total: number;
  percent?: number | null;
  message?: string | null;
  updated_at: number;
}

export interface ModelRuntime {
  state: "idle" | "preparing" | "ready" | "running" | "error" | string;
  message?: string | null;
  updated_at: number;
  voices: string[];
  progress?: ProgressState | null;
}

export interface ModelInfo {
  id: string;
  name: string;
  engine: string;
  repo: string;
  /** 官网 / 项目页（后端已按 repo 补全，空字符串 = 真的没有入口） */
  homepage: string;
  /** 只存在于清单、不进模型列表（自测 / 占位模型用） */
  hidden?: boolean;
  description: string;
  languages: string[];
  voices: Voice[];
  sample_rate: number;
  extras: string[];
  requires_gpu: boolean;
  /** 能做零样本克隆（界面会露出「克隆音色」上传区） */
  clone: boolean;
  size_hint: string;
  tags: string[];
  featured: boolean;
  probe: boolean;
  runtime: ModelRuntime;
  active: boolean;
  installed: boolean;
  weights_cached: boolean;
  weights: WeightsStatus;
  hub?: RepoInfo | null;
  /** 本机能不能用（例如 requires_gpu 但没检测到 CUDA） */
  usable: boolean;
  /** 不能用的原因，直接展示给用户 */
  blocked_reason?: string;
}

/** 一条克隆音色的参考音频（`<root>/voices` 里的一条） */
export interface VoiceFile {
  id: string;
  name: string;
  path: string;
  size: number;
  duration_ms?: number;
  created_at: string;
}

export interface VoicesResponse {
  voices: VoiceFile[];
  dir: string;
}

export interface GpuInfo {
  available: boolean;
  /** false 表示没探测出来（既不是有也不是没有），别当成「没有」 */
  known: boolean;
  name: string;
  source: string;
  reason: string;
}

export interface EnvStatus {
  ready: boolean;
  tool: string;
  system_python?: string | null;
  venv_python?: string | null;
  extras: string[];
  modules: string[];
  base_python?: string | null;
  venv_base?: string | null;
  base_mismatch: boolean;
  message: string;
  gpu?: GpuInfo;
  /** 当前激活的环境组（空 = 共享环境） */
  active_group?: string;
}

/**
 * 一组共用一个 venv 的模型。依赖互相打架的模型（IndexTTS 2 要 torch 2.8 +
 * python 3.11）各占一个组，同一时间只能激活一组。
 */
export interface EnvGroup {
  name: string;
  label: string;
  venv_dir: string;
  python: string;
  models: string[];
  active: boolean;
  created: boolean;
  note: string;
  problem: string;
}

export interface PythonInterpreter {
  id: string;
  path: string;
  version: string;
  source: "managed" | "system" | "uv" | "env" | string;
  label: string;
  usable: boolean;
  selected: boolean;
}

export interface PythonReport {
  selected?: string | null;
  auto?: string | null;
  interpreters: PythonInterpreter[];
  managed: Record<string, string>;
  managed_bytes: number;
  platform: string;
  can_download: boolean;
  recommended: string[];
  message: string;
}

export interface PythonResponse {
  report: PythonReport;
  env: EnvStatus;
  groups?: EnvGroup[];
}

export interface ActivateEnvResponse {
  ok: boolean;
  env: EnvStatus;
  groups: EnvGroup[];
}

export interface PythonVersionsResponse {
  ok: boolean;
  versions: string[];
  error?: string;
}

export interface ModelsResponse {
  models: ModelInfo[];
  env: EnvStatus;
  /** 第一个启用的模型（兼容旧调用方） */
  active?: string | null;
  /** 全部启用的模型：合成页在这几个之间切换 */
  active_models?: string[];
  /** 本机 CUDA 探测结果（requires_gpu 的模型据此判断能不能用） */
  gpu?: GpuInfo;
}

export interface DirPair {
  models_dir: string;
  out_dir: string;
}

export interface SettingsResponse {
  layout: { models_dir?: string | null; out_dir?: string | null };
  models_dir: string;
  out_dir: string;
  defaults: DirPair;
  root: string;
}

export interface HistoryEntry {
  file: string;
  path: string;
  audio_url: string;
  bytes: number;
  created_at: number;
  model?: string | null;
  voice?: string | null;
  text?: string | null;
  sample_rate?: number | null;
  duration_ms?: number | null;
}

export interface HistoryResponse {
  items: HistoryEntry[];
  out_dir: string;
}

export interface EnvResponse {
  env: EnvStatus;
  paths: Record<string, string>;
  uv?: string | null;
}

export interface SynthResponse {
  model: string;
  voice?: string | null;
  audio_path: string;
  audio_url: string;
  sample_rate: number;
  duration_ms: number;
  meta: Record<string, unknown>;
}

export interface SynthJob {
  id: string;
  model: string;
  text: string;
  /** queued 排队 / running 推理中 / done 完成 / failed 失败 */
  state: "queued" | "running" | "done" | "failed";
  created_at: number;
  updated_at: number;
  elapsed_ms: number;
  result?: SynthResponse;
  error?: string;
}

export interface BaseEvent {
  type: "log" | "progress" | "status" | "env";
  ts: number;
}

export interface LogEvent extends BaseEvent {
  type: "log";
  source: string;
  level: string;
  message: string;
}

export interface ProgressEvent extends BaseEvent {
  type: "progress";
  source: string;
  stage: string;
  percent?: number | null;
  message: string;
  bytes?: ProgressBytes | null;
}

export interface StatusEvent extends BaseEvent {
  type: "status";
  model: string;
  state: string;
  message?: string | null;
}

export interface EnvEvent extends BaseEvent {
  type: "env";
  state: string;
  message: string;
}

export type AppEvent = LogEvent | ProgressEvent | StatusEvent | EnvEvent;

import type { ModelInfo } from "../types";

interface Props {
  model: ModelInfo;
  busy: string | null;
  onPrepare: (id: string) => void;
  onActivate: (id: string) => void;
  onDeactivate: (id: string) => void;
}

function formatBytes(bytes: number): string {
  if (!bytes) return "—";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return `${value.toFixed(value >= 100 ? 0 : 1)} ${units[unit]}`;
}

const PREPARE_LABEL: Record<string, string> = {
  downloading: "下载中…",
  ready: "重新准备",
  partial: "继续下载",
  missing: "准备",
};

function weightsText(w: ModelInfo["weights"] | undefined): string {
  if (!w) return "未下载";
  switch (w.state) {
    case "ready":
      return w.downloaded_bytes > 0
        ? `已就绪 · ${formatBytes(w.downloaded_bytes)}`
        : "无需权重";
    case "downloading":
      return `下载中 · ${bytesPair(w)}`;
    case "partial":
      return `未下完 · ${bytesPair(w)}`;
    default:
      return w.total_bytes > 0 ? `未下载 · 约 ${formatBytes(w.total_bytes)}` : "未下载";
  }
}

function elapsed(updatedAt: number): string {
  if (!updatedAt) return "";
  const secs = Math.max(0, Math.round((Date.now() - updatedAt) / 1000));
  if (secs < 60) return `已 ${secs} 秒`;
  return `已 ${Math.floor(secs / 60)} 分 ${secs % 60} 秒`;
}

function bytesPair(w: ModelInfo["weights"]): string {
  let text = formatBytes(w.downloaded_bytes);
  if (w.total_bytes > 0) text += ` / ${formatBytes(w.total_bytes)}`;
  if (w.percent != null) text += ` · ${Math.round(w.percent)}%`;
  if (w.files_total > 0) text += ` · ${w.files_done}/${w.files_total} 文件`;
  return text;
}

const STATE_LABEL: Record<string, string> = {
  idle: "未加载",
  preparing: "准备中",
  ready: "已就绪",
  running: "运行中",
  error: "错误",
};

export default function ModelCard({
  model,
  busy,
  onPrepare,
  onActivate,
  onDeactivate,
}: Props) {
  const state = model.runtime.state;
  const hub = model.hub ?? undefined;
  const weights = model.weights;
  const weightsReady = weights?.state === "ready";
  const downloading = weights?.state === "downloading";
  // 装依赖阶段没有百分比，但也得让用户看见「在动」
  const preparing = state === "preparing";
  const indeterminate = preparing && !downloading;
  const showBar = downloading || weights?.state === "partial" || indeterminate;
  const hubBadge = !hub
    ? null
    : hub.exists
      ? `${hub.files.length} 文件 · ${formatBytes(hub.total_bytes)}`
      : hub.error ?? "Hub 不可达";

  return (
    <article className={`card ${model.active ? "card-active" : ""}`}>
      <header className="card-head">
        <div>
          <h3>
            {model.name}
            {model.featured && <span className="pill pill-accent">推荐</span>}
          </h3>
          <p className="muted small">
            <code>{model.id}</code> · {model.engine}
            {model.repo ? ` · ${model.repo}` : " · 本地"}
          </p>
        </div>
        <span className={`dot dot-${state}`} title={STATE_LABEL[state] ?? state} />
      </header>

      <p className="desc">{model.description}</p>

      <div className="tags">
        {model.languages.map((lang) => (
          <span key={lang} className="pill">
            {lang}
          </span>
        ))}
        {model.voices.length > 0 && (
          <span className="pill">{model.voices.length} 音色</span>
        )}
        {model.requires_gpu && <span className="pill pill-warn">需要 GPU</span>}
        <span className="pill">{model.size_hint || "未标注体积"}</span>
      </div>

      {model.repo && (
        <div className="weights">
          <div className="weights-head">
            <span className="muted small">权重</span>
            <span className={weightsReady ? "ok small" : "muted small"}>
              {weightsText(weights)}
            </span>
          </div>
          {showBar && (
            <div
              className={`bar ${downloading || indeterminate ? "bar-live" : "bar-idle"}`}
              role="progressbar"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={indeterminate ? undefined : weights?.percent ?? undefined}
            >
              <span style={{ width: `${indeterminate ? 100 : weights?.percent ?? 100}%` }} />
            </div>
          )}
          {indeterminate && (
            <p className="muted small hint">
              {model.runtime.message || "正在装依赖…（第一次装 hf extras 会比较久）"}
              {elapsed(model.runtime.updated_at) ? ` · ${elapsed(model.runtime.updated_at)}` : ""}
            </p>
          )}
          {!weightsReady && !indeterminate && (
            <p className="muted small hint">
              {weights?.message ||
                (weights?.state === "partial"
                  ? "下载没完成，点「继续下载」从断点接着下，已下载的不会重复下。"
                  : "点「准备」会先装依赖再下载权重；下完才能激活。")}
            </p>
          )}
        </div>
      )}

      {hub && (
        <div className="hub-line">
          <span className={hub.exists ? "ok" : "warn"}>
            {hub.exists ? "Hub 可达" : "Hub 探测失败"}
          </span>
          <span className="muted small"> · {hubBadge}</span>
          {hub.pipeline_tag && (
            <span className="muted small"> · {hub.pipeline_tag}</span>
          )}
        </div>
      )}
      {!hub && model.probe && (
        <div className="hub-line muted small">Hub 信息未加载</div>
      )}

      <footer className="card-foot">
        <span className={`state state-${state}`}>
          {model.active ? "已激活" : STATE_LABEL[state] ?? state}
          {model.runtime.message ? ` · ${model.runtime.message}` : ""}
        </span>
        <div className="actions">
          <button
            className="btn ghost"
            disabled={busy !== null || downloading}
            title={downloading ? "下载进行中" : undefined}
            onClick={() => onPrepare(model.id)}
          >
            {PREPARE_LABEL[weights?.state ?? "missing"] ?? "准备"}
          </button>
          <button
            className="btn primary"
            disabled={busy !== null || model.active || !weightsReady}
            title={weightsReady ? undefined : "权重没下完，先点「准备」"}
            onClick={() => onActivate(model.id)}
          >
            {model.active ? "使用中" : "切换"}
          </button>
          {model.active && (
            <button
              className="btn danger"
              disabled={busy !== null}
              onClick={() => onDeactivate(model.id)}
            >
              卸载
            </button>
          )}
        </div>
      </footer>
    </article>
  );
}

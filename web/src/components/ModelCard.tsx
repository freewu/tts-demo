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
            disabled={busy !== null}
            onClick={() => onPrepare(model.id)}
          >
            准备
          </button>
          <button
            className="btn primary"
            disabled={busy !== null || model.active}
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

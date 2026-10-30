import { useState } from "react";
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
  ready: "重新下载",
  partial: "继续下载",
  missing: "下载",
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
  preparing: "下载中",
  ready: "已就绪",
  running: "运行中",
  error: "错误",
};

// ModelCard 默认只露三行（名字 / id·引擎·仓库 / 一句话描述），点标题行展开详情。
// 操作按钮固定在右上角，所以在窄栏里也始终可见、不用滚。
export default function ModelCard({
  model,
  busy,
  onPrepare,
  onActivate,
  onDeactivate,
}: Props) {
  const [open, setOpen] = useState(false);
  const state = model.runtime.state;
  const hub = model.hub ?? undefined;
  const weights = model.weights;
  const weightsReady = weights?.state === "ready";
  const downloading = weights?.state === "downloading";
  // 装依赖阶段没有百分比，但也得让用户看见「在动」
  const preparing = state === "preparing";
  const indeterminate = preparing && !downloading;
  const showBar = downloading || weights?.state === "partial" || indeterminate;
  const usable = model.usable !== false;
  const blocked = !usable ? model.blocked_reason || "本机不满足运行条件" : "";
  const hubBadge = !hub
    ? null
    : hub.exists
      ? `${hub.files.length} 文件 · ${formatBytes(hub.total_bytes)}`
      : hub.error ?? "Hub 不可达";

  const power = (() => {
    // 只给一个动作按钮：没下完「下载」、下完了「启用」、启用中「禁用」
    if (!weightsReady) {
      return (
        <button
          className="btn primary"
          disabled={busy !== null || downloading || !usable}
          title={downloading ? "下载进行中" : usable ? undefined : blocked}
          onClick={() => onPrepare(model.id)}
        >
          {PREPARE_LABEL[weights?.state ?? "missing"] ?? "下载"}
        </button>
      );
    }
    if (!model.active) {
      return (
        <button
          className="btn primary"
          disabled={busy !== null || !usable}
          title={usable ? undefined : blocked}
          onClick={() => onActivate(model.id)}
        >
          启用
        </button>
      );
    }
    return (
      <button className="btn ghost" disabled={busy !== null} onClick={() => onDeactivate(model.id)}>
        禁用
      </button>
    );
  })();

  return (
    <article className={`card ${model.active ? "card-active" : ""} ${open ? "card-open" : ""}`}>
      <header className="card-head">
        {/* 用 div 而不是 button：里面是 h3/p，button 只允许 phrasing content */}
        <div
          className="card-title"
          role="button"
          tabIndex={0}
          aria-expanded={open}
          title={open ? "收起详情" : "展开详情"}
          onClick={() => setOpen((v) => !v)}
          onKeyDown={(e) => {
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              setOpen((v) => !v);
            }
          }}
        >
          <h3>
            <span className="card-name">{model.name}</span>
            {model.featured && <span className="pill pill-accent">推荐</span>}
            {model.active && <span className="pill pill-ok">已启用</span>}
            {!usable && (
              <span className="pill pill-danger" title={blocked}>
                本机不可用
              </span>
            )}
            <span className={`chev ${open ? "chev-open" : ""}`} aria-hidden="true">
              ⌄
            </span>
          </h3>
          <p className="muted small card-meta">
            <code>{model.id}</code> · {model.engine}
            {model.repo ? ` · ${model.repo}` : " · 本地"}
          </p>
        </div>
        <div className="card-head-right">
          <span className={`dot dot-${state}`} title={STATE_LABEL[state] ?? state} />
          {/* 官网 / 项目页：清单里没写后端会按 HF 仓库拼，两边都空就不露 */}
          {model.homepage && (
            <a
              className="btn ghost btn-mini"
              href={model.homepage}
              target="_blank"
              rel="noreferrer noopener"
              title={`打开 ${model.homepage}`}
            >
              官网
            </a>
          )}
          {power}
        </div>
      </header>

      {/* 第三行：一句话描述，收起时截断成一行 */}
      <p className={open ? "desc" : "desc desc-clamp"}>{model.description}</p>

      {/* 下载/装依赖是「正在发生的事」，收起时也要能看见，不然以为卡住了 */}
      {!open && showBar && (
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

      {open && (
        <div className="card-detail">
          <div className="tags">
            {model.languages.map((lang) => (
              <span key={lang} className="pill">
                {lang}
              </span>
            ))}
            {model.voices.length > 0 && (
              <span className="pill">{model.voices.length} 音色</span>
            )}
            {model.clone && <span className="pill pill-accent">可克隆音色</span>}
            {model.requires_gpu && <span className="pill pill-warn">需要 GPU</span>}
            <span className="pill">{model.size_hint || "未标注体积"}</span>
            {model.tags?.map((tag) => (
              <span key={tag} className="pill">
                {tag}
              </span>
            ))}
          </div>

          {!usable && (
            <div className="alert alert-inline" role="status">
              {blocked}
            </div>
          )}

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
                      : "点「下载」会先装依赖再下载权重；下完才能启用。")}
                </p>
              )}
            </div>
          )}

          {model.homepage && (
            <div className="homepage-line">
              <span className="muted small">官网</span>
              <a href={model.homepage} target="_blank" rel="noreferrer noopener">
                {model.homepage}
              </a>
            </div>
          )}

          {hub && (
            <div className="hub-line">
              <span className={hub.exists ? "ok" : "warn"}>
                {hub.exists ? "Hub 可达" : "Hub 探测失败"}
              </span>
              <span className="muted small"> · {hubBadge}</span>
              {hub.pipeline_tag && <span className="muted small"> · {hub.pipeline_tag}</span>}
            </div>
          )}
          {!hub && model.probe && <div className="hub-line muted small">Hub 信息未加载</div>}

          <div className="card-status">
            <span className={`state state-${state}`}>
              {model.active ? "已启用" : STATE_LABEL[state] ?? state}
              {model.runtime.message ? ` · ${model.runtime.message}` : ""}
            </span>
            {model.voices.length > 0 && (
              <span className="muted small voices-line">
                音色：{model.voices.map((v) => v.name || v.id).join(" / ")}
              </span>
            )}
          </div>
        </div>
      )}
    </article>
  );
}

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, subscribeEvents } from "./api";
import HistoryPanel from "./components/HistoryPanel";
import LogPanel from "./components/LogPanel";
import ModelCard from "./components/ModelCard";
import PythonPanel from "./components/PythonPanel";
import SettingsPanel from "./components/SettingsPanel";
import SynthPanel from "./components/SynthPanel";
import type { AppEvent, EnvStatus, GpuInfo, ModelInfo } from "./types";

const MAX_EVENTS = 400;

// 模型列表的筛选维度（与 NSGo 桌面壳保持一致）。
type ModelFilter = "all" | "active" | "ready" | "missing" | "blocked" | "clone";

const FILTERS: { id: ModelFilter; label: string }[] = [
  { id: "all", label: "全部" },
  { id: "active", label: "已启用" },
  { id: "ready", label: "权重就绪" },
  { id: "missing", label: "还没下完" },
  { id: "blocked", label: "本机不可用" },
  { id: "clone", label: "可克隆" },
];

function matchFilter(model: ModelInfo, filter: ModelFilter): boolean {
  switch (filter) {
    case "active":
      return model.active;
    case "ready":
      return model.weights?.state === "ready";
    case "missing":
      return model.weights?.state !== "ready";
    case "blocked":
      return Boolean(model.blocked_reason);
    case "clone":
      return Boolean(model.clone);
    default:
      return true;
  }
}

export default function App() {
  const [models, setModels] = useState<ModelInfo[]>([]);
  const [env, setEnv] = useState<EnvStatus | null>(null);
  const [gpu, setGpu] = useState<GpuInfo | null>(null);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [events, setEvents] = useState<AppEvent[]>([]);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [showPython, setShowPython] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [filter, setFilter] = useState<ModelFilter>("all");
  // 每次合成成功 +1，让「生成记录」重新拉一遍
  const [historyRevision, setHistoryRevision] = useState(0);

  const modelsRef = useRef(models);
  modelsRef.current = models;

  const refresh = useCallback(async (probeHub = false) => {
    try {
      const data = await api.models(probeHub);
      setModels(data.models);
      setEnv(data.env);
      setGpu(data.gpu ?? data.env?.gpu ?? null);
      setActiveId(data.active ?? data.models.find((m) => m.active)?.id ?? null);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoaded(true);
    }
  }, []);

  useEffect(() => {
    void refresh(false);
  }, [refresh]);

  // 兜底轮询：Hub 预热、后台任务完成后即使没有 SSE 事件也能看到新状态
  useEffect(() => {
    const timer = window.setInterval(() => void refresh(false), 15000);
    return () => window.clearInterval(timer);
  }, [refresh]);

  // SSE：日志流 + 状态变化时刷新模型列表
  useEffect(() => {
    let pending: number | null = null;
    const unsubscribe = subscribeEvents((ev) => {
      setEvents((prev) => {
        const next = [...prev, ev];
        return next.length > MAX_EVENTS ? next.slice(next.length - MAX_EVENTS) : next;
      });
      if (ev.type === "status" || ev.type === "env") {
        if (pending === null) {
          pending = window.setTimeout(() => {
            pending = null;
            void refresh(false);
          }, 300);
        }
      }
    });
    return () => {
      unsubscribe();
      if (pending !== null) window.clearTimeout(pending);
    };
  }, [refresh]);

  const guard = useCallback(
    async (label: string, fn: () => Promise<unknown>) => {
      setBusy(label);
      setError(null);
      try {
        await fn();
        await refresh(false);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(null);
      }
    },
    [refresh],
  );

  const onPrepare = useCallback(
    (id: string) => guard(`准备 ${id}`, () => api.prepare(id)),
    [guard],
  );
  const onActivate = useCallback(
    (id: string) => guard(`切换 ${id}`, () => api.activate(id)),
    [guard],
  );
  const onDeactivate = useCallback(
    (id: string) => guard(`卸载 ${id}`, () => api.deactivate(id)),
    [guard],
  );

  const featured = useMemo(() => {
    const sorted = [...models];
    sorted.sort((a, b) => {
      if (a.featured !== b.featured) return a.featured ? -1 : 1;
      if (a.active !== b.active) return a.active ? -1 : 1;
      return a.name.localeCompare(b.name);
    });
    return sorted;
  }, [models]);

  // 每个筛选维度下有多少个（胶囊上直接显示，不用点进去才知道）
  const counts = useMemo(() => {
    const out = {} as Record<ModelFilter, number>;
    for (const f of FILTERS) out[f.id] = models.filter((m) => matchFilter(m, f.id)).length;
    return out;
  }, [models]);

  const shown = useMemo(
    () => featured.filter((m) => matchFilter(m, filter)),
    [featured, filter],
  );

  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <img className="logo" src="/logo.png" alt="TTS Manager" />
          <div>
            <h1>Manager</h1>
            <p className="muted small">切换模型 · 内置 Python 环境 · NSGo 桌面壳</p>
          </div>
        </div>

        <div className="topbar-right">
          <span className={`pill ${env?.ready ? "pill-ok" : "pill-warn"}`}>
            {env ? (env.ready ? `python 就绪 (${env.tool})` : env.message) : "检测环境…"}
          </span>
          {gpu && gpu.known && (
            <span className={`pill ${gpu.available ? "pill-ok" : "pill-warn"}`} title={gpu.reason}>
              {gpu.available ? `CUDA · ${gpu.name || "可用"}` : "无 CUDA"}
            </span>
          )}
          {env && !env.ready && (
            <button
              className="btn primary"
              disabled={busy !== null}
              onClick={() => guard("准备 python 环境", () => api.setupEnv(undefined, false))}
            >
              一键准备环境
            </button>
          )}
          <button className="btn ghost" onClick={() => setShowPython(true)}>
            Python 环境
          </button>
          <button className="btn ghost" onClick={() => setShowSettings(true)}>
            设置
          </button>
          <button
            className="btn ghost"
            disabled={busy !== null}
            onClick={() => guard("刷新模型", () => api.models(true))}
          >
            刷新 / 探测 Hub
          </button>
        </div>
      </header>

      {error && <div className="alert">{error}</div>}
      {busy && <div className="banner">{busy}…（详见下方日志）</div>}

      <main className="layout">
        <section className="models">
          <div className="section-head">
            <h2>模型</h2>
            <span className="muted small">
              {filter === "all"
                ? `共 ${models.length} 个模型`
                : `${FILTERS.find((f) => f.id === filter)?.label} · 显示 ${shown.length} / 共 ${models.length} 个模型`}
            </span>
          </div>
          <div className="filters" role="group" aria-label="模型筛选">
            {FILTERS.map((f) => (
              <button
                key={f.id}
                className={`chip chip-btn ${filter === f.id ? "chip-on" : ""}`}
                aria-pressed={filter === f.id}
                onClick={() => setFilter(f.id)}
              >
                {f.label} {counts[f.id]}
              </button>
            ))}
          </div>
          {gpu && gpu.known && !gpu.available && (
            <div className="alert alert-inline">
              {`本机没有检测到可用的 CUDA（${gpu.reason || gpu.source}）。标了「需要 GPU」的模型在这里只会显示「本机不可用」，不会被下载。CPU 上能跑的：kokoro-82m / chattts / xtts-v2 / edge-tts。`}
            </div>
          )}
          {!loaded && <div className="muted">加载中…</div>}
          {loaded && shown.length === 0 && (
            <div className="card muted">
              没有「{FILTERS.find((f) => f.id === filter)?.label}」的模型，换个筛选条件看看。
            </div>
          )}
          {shown.map((model) => (
            <ModelCard
              key={model.id}
              model={model}
              busy={busy}
              onPrepare={onPrepare}
              onActivate={onActivate}
              onDeactivate={onDeactivate}
            />
          ))}
        </section>

        <section className="workbench">
          <SynthPanel
            models={models}
            activeId={activeId}
            onSynthesized={() => setHistoryRevision((n) => n + 1)}
          />
          <HistoryPanel revision={historyRevision} />
          <LogPanel events={events} />
        </section>
      </main>

      <SettingsPanel
        open={showSettings}
        onClose={() => setShowSettings(false)}
        onChange={() => void refresh(true)}
      />

      <PythonPanel
        open={showPython}
        onClose={() => setShowPython(false)}
        env={env}
        onChange={() => void refresh(false)}
      />

      <footer className="footer muted small">
        {env?.venv_python ? `venv: ${env.venv_python}` : "python 环境尚未创建"} ·
        {env?.base_python ? ` 基础解释器: ${env.base_python}` : " 基础解释器: 自动探测"} ·
        API: /api/models · /api/settings · /api/history · /api/synthesize（异步任务） · /api/events
      </footer>
    </div>
  );
}

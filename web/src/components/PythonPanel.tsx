import { useCallback, useEffect, useState } from "react";
import { api } from "../api";
import type { EnvGroup, EnvStatus, PythonReport } from "../types";

interface Props {
  open: boolean;
  onClose: () => void;
  /** venv 状态（由 App 传入，保证和顶栏一致） */
  env: EnvStatus | null;
  /** 操作完成后通知 App 刷新模型/环境 */
  onChange: () => void;
}

const SOURCE_LABEL: Record<string, string> = {
  managed: "应用内置",
  system: "系统",
  uv: "uv 托管",
  env: "环境变量",
};

function mb(bytes: number): string {
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}

export default function PythonPanel({ open, onClose, env, onChange }: Props) {
  const [report, setReport] = useState<PythonReport | null>(null);
  const [groups, setGroups] = useState<EnvGroup[]>([]);
  const [versions, setVersions] = useState<string[] | null>(null);
  const [versionError, setVersionError] = useState<string | null>(null);
  const [custom, setCustom] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async (refresh: boolean) => {
    try {
      const data = await api.python(refresh);
      setReport(data.report);
      setGroups(data.groups ?? []);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  useEffect(() => {
    if (!open) return;
    void load(false);
  }, [open, load]);

  const run = useCallback(
    async (label: string, fn: () => Promise<unknown>) => {
      setBusy(label);
      setError(null);
      try {
        await fn();
        // 下载/重建是后台任务，先给个即时反馈再刷新
        await load(true);
        onChange();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(null);
      }
    },
    [load, onChange],
  );

  const loadVersions = useCallback(async () => {
    setBusy("查询可下载版本");
    setVersionError(null);
    try {
      const data = await api.pythonVersions();
      setVersions(data.versions);
      if (!data.ok) setVersionError(data.error ?? "查询失败");
    } catch (err) {
      setVersionError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(null);
    }
  }, []);

  if (!open) return null;

  const selected = report?.selected ?? null;

  return (
    <div className="drawer-backdrop" onClick={onClose}>
      <aside className="drawer" onClick={(e) => e.stopPropagation()}>
        <header className="drawer-head">
          <div>
            <h2>Python 环境</h2>
            <p className="muted small">
              {report ? report.message : "加载中…"}
              {report ? ` · 平台 ${report.platform}` : ""}
            </p>
          </div>
          <div className="row">
            <button
              className="btn ghost"
              disabled={busy !== null}
              onClick={() => void load(true)}
            >
              重新探测
            </button>
            <button className="btn ghost" onClick={onClose}>
              关闭
            </button>
          </div>
        </header>

        {error && <div className="alert">{error}</div>}
        {busy && <div className="banner">{busy}…（进度见日志面板）</div>}

        {groups.length > 1 && (
          <section className="drawer-section">
            <h3>
              环境组 <span className="muted small">同一时间只能激活一组</span>
            </h3>
            <p className="muted small">
              依赖互相冲突的模型各用一个 venv（比如 IndexTTS 2 要 python 3.11 + torch 2.8）。
              切到哪一组，别的组的模型就先不可用；切回来不用重装。
            </p>
            <div className="list">
              {groups.map((g) => (
                <div key={g.name} className={`list-row ${g.active ? "list-row-active" : ""}`}>
                  <div className="list-main">
                    <div className="row">
                      <strong>{g.label}</strong>
                      {g.active && <span className="chip chip-ok">已激活</span>}
                      {g.python && <span className="chip">python {g.python}</span>}
                      <span className="chip">{g.created ? "venv 已建" : "venv 未建"}</span>
                    </div>
                    <div className="mono small muted">{g.venv_dir}</div>
                    {g.note && <div className="small muted">{g.note}</div>}
                    {g.problem && (
                      <div className="small" style={{ color: "var(--warn)" }}>
                        {g.problem}
                      </div>
                    )}
                  </div>
                  <button
                    className="btn ghost"
                    disabled={busy !== null || g.active}
                    onClick={() =>
                      void run(`切到${g.label}`, async () => {
                        const res = await api.activateEnv(g.name);
                        setGroups(res.groups);
                      })
                    }
                  >
                    {g.active ? "使用中" : "用这组"}
                  </button>
                </div>
              ))}
            </div>
          </section>
        )}

        <section className="drawer-section">
          <h3>当前虚拟环境</h3>
          <dl className="kv">
            <dt>状态</dt>
            <dd>
              <span className={`pill ${env?.ready ? "pill-ok" : "pill-warn"}`}>
                {env ? (env.ready ? `就绪（${env.tool}）` : env.message) : "未知"}
              </span>
            </dd>
            <dt>基础解释器</dt>
            <dd className="mono">{env?.base_python ?? "（自动探测系统 python）"}</dd>
            <dt>venv 路径</dt>
            <dd className="mono">{env?.venv_python ?? "尚未创建"}</dd>
            <dt>创建时使用</dt>
            <dd className="mono">{env?.venv_base ?? "—"}</dd>
          </dl>
          {env?.base_mismatch && (
            <div className="alert small">
              解释器已切换，但 venv 还是旧解释器创建的。点"重建 venv"应用（会重装依赖）。
            </div>
          )}
          <div className="row">
            <button
              className="btn primary"
              disabled={busy !== null}
              onClick={() => void run("重建 venv", () => api.pythonRecreate())}
            >
              重建 venv（重装依赖）
            </button>
          </div>
        </section>

        <section className="drawer-section">
          <h3>
            可用解释器{" "}
            <span className="muted small">{report?.interpreters.length ?? 0} 个</span>
          </h3>
          <div className="list">
            {report?.interpreters.map((it) => (
              <div key={it.id} className={`list-row ${it.selected ? "list-row-active" : ""}`}>
                <div className="list-main">
                  <div className="row">
                    <strong>CPython {it.version}</strong>
                    <span className="chip">{SOURCE_LABEL[it.source] ?? it.source}</span>
                    {it.selected && <span className="chip chip-ok">使用中</span>}
                    {!it.usable && <span className="chip chip-warn">版本过低</span>}
                  </div>
                  <div className="mono small muted">{it.path}</div>
                </div>
                <button
                  className="btn ghost"
                  disabled={busy !== null || it.selected || !it.usable}
                  onClick={() => void run(`选择 ${it.version}`, () => api.pythonSelect(it.path))}
                >
                  {it.selected ? "已选择" : "使用"}
                </button>
              </div>
            ))}
            {report && report.interpreters.length === 0 && (
              <p className="muted small">没有发现解释器，先在下面下载一个内置版本。</p>
            )}
          </div>
          <div className="row">
            <button
              className="btn ghost"
              disabled={busy !== null || selected === null}
              onClick={() => void run("恢复自动探测", () => api.pythonSelect(null))}
            >
              恢复自动探测（用系统 python）
            </button>
          </div>
        </section>

        <section className="drawer-section">
          <h3>
            应用内置版本{" "}
            <span className="muted small">
              {report ? `${Object.keys(report.managed).length} 个 · ${mb(report.managed_bytes)}` : ""}
            </span>
          </h3>
          <div className="list">
            {report &&
              Object.entries(report.managed).map(([version, path]) => (
                <div key={version} className="list-row">
                  <div className="list-main">
                    <div className="row">
                      <strong>CPython {version}</strong>
                      <span className="chip chip-ok">内置</span>
                    </div>
                    <div className="mono small muted">{path}</div>
                  </div>
                  <div className="row">
                    <button
                      className="btn ghost"
                      disabled={busy !== null}
                      onClick={() => void run(`选择 ${version}`, () => api.pythonSelect(path))}
                    >
                      使用
                    </button>
                    <button
                      className="btn ghost danger"
                      disabled={busy !== null}
                      onClick={() => {
                        if (!window.confirm(`删除内置 python ${version}？`)) return;
                        void run(`删除 ${version}`, () => api.pythonRemove(version));
                      }}
                    >
                      删除
                    </button>
                  </div>
                </div>
              ))}
            {report && Object.keys(report.managed).length === 0 && (
              <p className="muted small">还没有下载任何版本。</p>
            )}
          </div>
        </section>

        <section className="drawer-section">
          <h3>下载新版本</h3>
          <p className="muted small">
            从 python-build-standalone 拉取独立 CPython，解压到数据目录的 <code>pythons/</code>，
            不污染系统环境。直连 GitHub 失败时会自动尝试镜像。
          </p>
          <div className="row wrap">
            {(report?.recommended ?? ["3.12", "3.11", "3.10"]).map((v) => (
              <button
                key={v}
                className="btn ghost"
                disabled={busy !== null || !report?.can_download}
                onClick={() => void run(`下载 python ${v}`, () => api.pythonInstall(v))}
              >
                下载 {v}
              </button>
            ))}
            <input
              className="input"
              placeholder="例如 3.12.7"
              value={custom}
              onChange={(e) => setCustom(e.target.value)}
            />
            <button
              className="btn primary"
              disabled={busy !== null || custom.trim() === "" || !report?.can_download}
              onClick={() => void run(`下载 python ${custom}`, () => api.pythonInstall(custom.trim()))}
            >
              下载指定版本
            </button>
          </div>
          <div className="row">
            <button className="btn ghost" disabled={busy !== null} onClick={() => void loadVersions()}>
              查询可下载版本
            </button>
            {versionError && <span className="small danger-text">{versionError}</span>}
          </div>
          {versions && (
            <div className="row wrap small mono">
              {versions.slice(0, 40).map((v) => (
                <span key={v} className="chip">
                  {v}
                </span>
              ))}
            </div>
          )}
        </section>
      </aside>
    </div>
  );
}

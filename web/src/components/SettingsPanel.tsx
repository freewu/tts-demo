import { useCallback, useEffect, useState } from "react";
import { api } from "../api";
import type { SettingsResponse } from "../types";

interface Props {
  open: boolean;
  onClose: () => void;
  /** 目录变了：让 App 刷新（模型缓存位置/产物位置都会变） */
  onChange: () => void;
}

/** 设置：权重目录 + 产物目录。留空即用默认。 */
export default function SettingsPanel({ open, onClose, onChange }: Props) {
  const [data, setData] = useState<SettingsResponse | null>(null);
  const [modelsDir, setModelsDir] = useState("");
  const [outDir, setOutDir] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const apply = useCallback((res: SettingsResponse) => {
    setData(res);
    setModelsDir(res.layout.models_dir ?? "");
    setOutDir(res.layout.out_dir ?? "");
  }, []);

  const load = useCallback(async () => {
    try {
      apply(await api.settings());
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [apply]);

  useEffect(() => {
    if (!open) return;
    setNotice(null);
    void load();
  }, [open, load]);

  const save = useCallback(
    async (label: string, layout: { models_dir?: string; out_dir?: string }) => {
      setBusy(label);
      setError(null);
      setNotice(null);
      try {
        apply(await api.saveSettings(layout));
        setNotice(`${label}成功`);
        onChange();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(null);
      }
    },
    [apply, onChange],
  );

  if (!open) return null;

  return (
    <div className="drawer-backdrop" onClick={onClose}>
      <aside className="drawer" onClick={(e) => e.stopPropagation()}>
        <header className="drawer-head">
          <div>
            <h2>设置</h2>
            <p className="muted small">
              权重与产物放哪儿 · 数据目录 {data?.root ?? "…"}
            </p>
          </div>
          <div className="row">
            <button className="btn ghost" onClick={onClose}>
              关闭
            </button>
          </div>
        </header>

        {error && <div className="alert">{error}</div>}
        {notice && <div className="banner">{notice}</div>}

        <section className="drawer-section">
          <h3>权重目录</h3>
          <p className="muted small">
            模型权重与 HuggingFace 缓存（HF_HOME）都存在这里。换目录后旧权重不会跟过来。
          </p>
          <input
            value={modelsDir}
            placeholder="留空 = 使用默认目录"
            onChange={(e) => setModelsDir(e.target.value)}
          />
          <p className="muted small">
            当前生效：{data?.models_dir ?? "—"} · 默认：{data?.defaults.models_dir ?? "—"}
          </p>
          <div className="row">
            <button
              className="btn primary"
              disabled={busy !== null}
              onClick={() => void save("保存权重目录", { models_dir: modelsDir })}
            >
              保存
            </button>
            <button className="btn ghost" disabled={busy !== null} onClick={() => setModelsDir("")}>
              清空
            </button>
          </div>
        </section>

        <section className="drawer-section">
          <h3>生成音频目录</h3>
          <p className="muted small">合成的 wav / mp3 与「生成记录」都落在这里。</p>
          <input
            value={outDir}
            placeholder="留空 = 使用默认目录"
            onChange={(e) => setOutDir(e.target.value)}
          />
          <p className="muted small">
            当前生效：{data?.out_dir ?? "—"} · 默认：{data?.defaults.out_dir ?? "—"}
          </p>
          <div className="row">
            <button
              className="btn primary"
              disabled={busy !== null}
              onClick={() => void save("保存音频目录", { out_dir: outDir })}
            >
              保存
            </button>
            <button className="btn ghost" disabled={busy !== null} onClick={() => setOutDir("")}>
              清空
            </button>
          </div>
        </section>

        <section className="drawer-section">
          <h3>恢复默认</h3>
          <p className="muted small">两个目录都回到数据目录下的默认位置。</p>
          <button
            className="btn ghost"
            disabled={busy !== null}
            onClick={() => void save("恢复默认目录", { models_dir: "", out_dir: "" })}
          >
            恢复默认目录
          </button>
        </section>
      </aside>
    </div>
  );
}

import { useCallback, useEffect, useState } from "react";
import { api } from "../api";
import type { HistoryEntry } from "../types";

interface Props {
  /** 合成完成后由 App 递增，用来刷新列表 */
  revision: number;
}

function when(ms: number): string {
  if (!ms) return "—";
  return new Date(ms).toLocaleString();
}

function seconds(ms?: number | null): string {
  if (!ms) return "";
  return `${(ms / 1000).toFixed(2)} 秒`;
}

function size(bytes: number): string {
  if (!bytes) return "";
  const units = ["B", "KiB", "MiB", "GiB"];
  let value = bytes;
  let i = 0;
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024;
    i += 1;
  }
  return `${value.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

/** 生成记录：产物目录里的音频，新的在前。 */
export default function HistoryPanel({ revision }: Props) {
  const [items, setItems] = useState<HistoryEntry[]>([]);
  const [outDir, setOutDir] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const data = await api.history(100);
      setItems(data.items);
      setOutDir(data.out_dir);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load, revision]);

  const remove = useCallback(
    async (file: string) => {
      setBusy(file);
      setError(null);
      try {
        await api.deleteHistory(file);
        await load();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(null);
      }
    },
    [load],
  );

  return (
    <section className="panel">
      <header className="panel-head">
        <h2>生成记录</h2>
        <span className="muted small">{outDir || `${items.length} 条`}</span>
        <div className="row">
          <button className="btn ghost" onClick={() => void load()}>
            刷新
          </button>
        </div>
      </header>

      {error && <div className="alert">{error}</div>}
      {items.length === 0 && <p className="muted small">还没有记录：合成成功后会自动出现在这里。</p>}

      <ul className="history">
        {items.map((item) => (
          <li key={item.file}>
            <div className="history-main">
              <strong>{item.model ?? "未知模型"}</strong>
              <span className="pill">{item.voice ?? "默认音色"}</span>
              <span className="muted small">{when(item.created_at)}</span>
              <span className="muted small">{seconds(item.duration_ms)}</span>
              <span className="muted small">{size(item.bytes)}</span>
            </div>
            {item.text && <p className="muted small history-text">“{item.text}”</p>}
            <div className="row">
              <audio controls preload="none" src={api.audioUrl(item.audio_url)} />
              <button
                className="btn ghost"
                disabled={busy !== null}
                onClick={() => void remove(item.file)}
              >
                {busy === item.file ? "删除中…" : "删除"}
              </button>
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}

import { useEffect, useRef, useState } from "react";
import type { AppEvent } from "../types";

interface Props {
  events: AppEvent[];
}

function fmt(bytes: number): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit += 1;
  }
  return unit === 0 ? `${value} B` : `${value.toFixed(1)} ${units[unit]}`;
}

function line(ev: AppEvent): { cls: string; text: string } {
  switch (ev.type) {
    case "log":
      return {
        cls: `log-${ev.level}`,
        text: `[${ev.source}/${ev.level}] ${ev.message}`,
      };
    case "progress": {
      // 下载进度带字节数时单独拼一小段，(done/total) 比百分比更好核对
      let amount = "";
      if (ev.bytes) {
        amount = ev.bytes.total > 0
          ? `${fmt(ev.bytes.done)} / ${fmt(ev.bytes.total)} `
          : `${fmt(ev.bytes.done)} `;
      }
      return {
        cls: "log-progress",
        text: `[${ev.source}/${ev.stage}] ${amount}${ev.percent != null ? `${ev.percent.toFixed(0)}% ` : ""}${ev.message}`,
      };
    }
    case "status":
      return {
        cls: "log-status",
        text: `[${ev.model}] ${ev.state}${ev.message ? ` · ${ev.message}` : ""}`,
      };
    case "env":
      return { cls: "log-env", text: `[env/${ev.state}] ${ev.message}` };
  }
}

export default function LogPanel({ events }: Props) {
  const [hideStderr, setHideStderr] = useState(false);
  const [paused, setPaused] = useState(false);
  const [copied, setCopied] = useState<"all" | number | null>(null);
  const boxRef = useRef<HTMLDivElement>(null);

  // 复制走剪贴板 API；不强求 HTTPS，老浏览器退回 execCommand 会太啰嗦，直接提示失败
  async function copy(text: string, mark: "all" | number) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(mark);
      window.setTimeout(() => setCopied(null), 1600);
    } catch {
      setCopied(null);
    }
  }

  const visible = events.filter(
    (ev) => !hideStderr || !(ev.type === "log" && ev.level === "stderr"),
  );

  useEffect(() => {
    if (paused) return;
    const box = boxRef.current;
    if (box) box.scrollTop = box.scrollHeight;
  }, [visible.length, paused]);

  return (
    <section className="panel panel-log">
      <header className="panel-head">
        <h2>日志</h2>
        <div className="row row-tight">
          <label className="checkbox">
            <input
              type="checkbox"
              checked={hideStderr}
              onChange={(e) => setHideStderr(e.target.checked)}
            />
            隐藏 stderr
          </label>
          <label className="checkbox">
            <input
              type="checkbox"
              checked={paused}
              onChange={(e) => setPaused(e.target.checked)}
            />
            暂停滚动
          </label>
          <button
            type="button"
            className="btn ghost"
            disabled={visible.length === 0}
            onClick={() => copy(visible.map((ev) => line(ev).text).join("\n"), "all")}
          >
            {copied === "all" ? "已复制" : "复制全部"}
          </button>
          <span className="muted small">{visible.length} 条</span>
        </div>
      </header>
      <div className="logbox" ref={boxRef}>
        {visible.map((ev, i) => {
          const { cls, text } = line(ev);
          return (
            <div key={`${ev.ts}-${i}`} className={`logline ${cls}`}>
              <span>{text}</span>
              <button
                type="button"
                className="logcopy"
                title="复制这一行"
                onClick={() => copy(text, i)}
              >
                {copied === i ? "已复制" : "复制"}
              </button>
            </div>
          );
        })}
        {visible.length === 0 && <div className="muted small">暂无日志</div>}
      </div>
    </section>
  );
}

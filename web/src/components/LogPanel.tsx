import { useEffect, useRef, useState } from "react";
import type { AppEvent } from "../types";

interface Props {
  events: AppEvent[];
}

function line(ev: AppEvent): { cls: string; text: string } {
  switch (ev.type) {
    case "log":
      return {
        cls: `log-${ev.level}`,
        text: `[${ev.source}/${ev.level}] ${ev.message}`,
      };
    case "progress":
      return {
        cls: "log-progress",
        text: `[${ev.source}/${ev.stage}] ${ev.percent != null ? `${ev.percent.toFixed(0)}% ` : ""}${ev.message}`,
      };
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
  const boxRef = useRef<HTMLDivElement>(null);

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
          <span className="muted small">{visible.length} 条</span>
        </div>
      </header>
      <div className="logbox" ref={boxRef}>
        {visible.map((ev, i) => {
          const { cls, text } = line(ev);
          return (
            <div key={`${ev.ts}-${i}`} className={`logline ${cls}`}>
              {text}
            </div>
          );
        })}
        {visible.length === 0 && <div className="muted small">暂无日志</div>}
      </div>
    </section>
  );
}

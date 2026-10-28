import { useEffect, useMemo, useState } from "react";
import { api } from "../api";
import type { ModelInfo, SynthResponse } from "../types";

interface Props {
  models: ModelInfo[];
  activeId: string | null;
}

export default function SynthPanel({ models, activeId }: Props) {
  const [modelId, setModelId] = useState<string>(activeId ?? models[0]?.id ?? "mock");
  const [text, setText] = useState("你好，这是 TTS Manager 的合成测试。");
  const [voice, setVoice] = useState<string>("");
  const [speed, setSpeed] = useState(1);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<SynthResponse | null>(null);

  useEffect(() => {
    if (activeId) setModelId(activeId);
  }, [activeId]);

  const model = useMemo(
    () => models.find((m) => m.id === modelId) ?? models[0],
    [models, modelId],
  );

  const voices = useMemo(() => {
    if (!model) return [];
    const runtimeVoices = model.runtime.voices ?? [];
    if (runtimeVoices.length > 0) {
      return runtimeVoices.map((id) => {
        const found = model.voices.find((v) => v.id === id);
        return { id, label: found?.name ? `${found.name}` : id };
      });
    }
    return model.voices.map((v) => ({ id: v.id, label: v.name || v.id }));
  }, [model]);

  useEffect(() => {
    setVoice(voices[0]?.id ?? "");
  }, [voices]);

  async function run() {
    if (!model) return;
    setBusy(true);
    setError(null);
    try {
      const resp = await api.synthesize({
        model: model.id,
        text,
        voice: voice || undefined,
        speed,
      });
      setResult(resp);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="panel">
      <header className="panel-head">
        <h2>合成测试</h2>
        <span className="muted small">{model ? model.name : "无模型"}</span>
      </header>

      <div className="row">
        <label>
          模型
          <select value={modelId} onChange={(e) => setModelId(e.target.value)}>
            {models.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name}
                {m.active ? "（激活）" : ""}
              </option>
            ))}
          </select>
        </label>

        <label>
          音色
          <select value={voice} onChange={(e) => setVoice(e.target.value)}>
            {voices.map((v) => (
              <option key={v.id} value={v.id}>
                {v.label}
              </option>
            ))}
          </select>
        </label>

        <label>
          语速 <span className="muted">{speed.toFixed(2)}x</span>
          <input
            type="range"
            min={0.5}
            max={2}
            step={0.05}
            value={speed}
            onChange={(e) => setSpeed(Number(e.target.value))}
          />
        </label>
      </div>

      <textarea
        value={text}
        rows={5}
        onChange={(e) => setText(e.target.value)}
        placeholder="输入要合成的文本…"
      />

      <div className="row row-end">
        <button className="btn primary" onClick={run} disabled={busy || !text.trim()}>
          {busy ? "合成中…" : "合成"}
        </button>
      </div>

      {error && <div className="alert">{error}</div>}

      {result && (
        <div className="result">
          <audio controls src={api.audioUrl(result.audio_url)} />
          <p className="muted small">
            {result.sample_rate} Hz · {result.duration_ms} ms · 音色{" "}
            {result.voice ?? "默认"}
          </p>
        </div>
      )}
    </section>
  );
}

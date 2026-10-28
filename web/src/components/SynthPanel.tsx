import { useEffect, useMemo, useState } from "react";
import { api } from "../api";
import type { ModelInfo, SynthResponse } from "../types";

interface Props {
  models: ModelInfo[];
  activeId: string | null;
  /** 合成成功：通知 App 刷新「生成记录」 */
  onSynthesized?: () => void;
}

const isUsable = (m: ModelInfo) => m.weights?.state === "ready";

export default function SynthPanel({ models, activeId, onSynthesized }: Props) {
  // 只有「已启用」的模型能在这里选（还要求权重就绪，否则点了也是 409）
  const enabled = useMemo(() => models.filter((m) => m.active), [models]);
  const fallback = useMemo(
    () => enabled.find(isUsable) ?? enabled[0],
    [enabled],
  );
  const [modelId, setModelId] = useState<string>(fallback?.id ?? "");
  const [text, setText] = useState("你好，这是 TTS Manager 的合成测试。");
  const [voice, setVoice] = useState<string>("");
  const [speed, setSpeed] = useState(1);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<SynthResponse | null>(null);

  useEffect(() => {
    const hit = enabled.find((m) => m.id === activeId);
    if (hit && isUsable(hit)) setModelId(hit.id);
  }, [activeId, enabled]);

  // 选中的模型如果被禁用 / 权重没了，自动退回一个能用的
  useEffect(() => {
    const hit = enabled.find((m) => m.id === modelId);
    if ((!hit || !isUsable(hit)) && fallback) setModelId(fallback.id);
  }, [enabled, modelId, fallback]);

  const model = useMemo(
    () => enabled.find((m) => m.id === modelId) ?? fallback,
    [enabled, fallback, modelId],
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
      onSynthesized?.();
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
            {enabled.length === 0 && <option value="">还没有启用的模型</option>}
            {enabled.map((m) => (
              <option key={m.id} value={m.id} disabled={!isUsable(m)}>
                {m.name}
                {isUsable(m) ? "" : "（未就绪）"}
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

      {busy && (
        <div className="weights">
          <div className="bar bar-live">
            <span style={{ width: "100%" }} />
          </div>
          <p className="hint muted small">模型在跑推理，第一次会久一点；完成后会自动出现在「生成记录」里。</p>
        </div>
      )}

      <div className="row row-end">
        {enabled.length === 0 && (
          <span className="muted small">还没有启用的模型：去「模型」页点「启用」（权重没下完就先「下载」）</span>
        )}
        {model && enabled.length > 0 && !isUsable(model) && (
          <span className="muted small">这个模型还没就绪，先去「模型」页点「下载」</span>
        )}
        <button
          className="btn primary"
          onClick={run}
          disabled={busy || !text.trim() || !model || !isUsable(model)}
        >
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

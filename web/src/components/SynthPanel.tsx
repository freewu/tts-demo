import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api } from "../api";
import type { ModelInfo, SynthResponse, VoiceFile } from "../types";

interface Props {
  models: ModelInfo[];
  activeId: string | null;
  /** 合成成功：通知 App 刷新「生成记录」 */
  onSynthesized?: () => void;
}

const isUsable = (m: ModelInfo) => m.weights?.state === "ready";

/** 秒数：等十分钟的时候「已等待 613 秒」不如「10 分 13 秒」好读 */
function formatElapsed(ms: number): string {
  const total = Math.max(0, Math.round(ms / 1000));
  if (total < 60) return `${total} 秒`;
  const minutes = Math.floor(total / 60);
  const seconds = total % 60;
  return `${minutes} 分 ${seconds} 秒`;
}

export default function SynthPanel({ models, activeId, onSynthesized }: Props) {
  // 只有「已启用」的模型能在这里选（还要求权重就绪，否则点了也是 409）
  // 启用状态记在盘上（config/state.toml），所以切了环境组以后可能出现
  // 「已启用但本机不能用」的模型（另一个组的模型被互斥拦下）：这种不进下拉框。
  const enabled = useMemo(
    () => models.filter((m) => m.active && !m.blocked_reason),
    [models],
  );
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
  // 异步任务：POST 只排队，真正跑多久都靠轮询这个 id
  const [jobId, setJobId] = useState<string | null>(null);
  const [elapsedMs, setElapsedMs] = useState(0);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  // 克隆音色：参考音频库 + 当前选中的那条 + 参考文本
  const [clones, setClones] = useState<VoiceFile[]>([]);
  const [refAudio, setRefAudio] = useState<string>("");
  const [refText, setRefText] = useState<string>("");
  const [uploading, setUploading] = useState(false);
  const fileInput = useRef<HTMLInputElement | null>(null);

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

  // 音色只在「换模型」或「音色列表变了」时校正一次：
  // 之前是直接依赖 voices 数组，而 models 每 15 秒轮询一次、SSE 也会刷，
  // 数组每次都是新对象 → 用户刚选的音色立刻被打回第一个（看起来就是「切不了」）。
  const voiceKey = voices.map((v) => v.id).join(",");
  useEffect(() => {
    setVoice((current) =>
      current && voices.some((v) => v.id === current)
        ? current
        : (voices[0]?.id ?? ""),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [modelId, voiceKey]);

  const loadClones = useCallback(() => {
    api
      .voices()
      .then((data) => setClones(data.voices ?? []))
      .catch(() => setClones([]));
  }, []);

  useEffect(() => {
    loadClones();
  }, [loadClones]);

  // 换模型时清掉克隆选择，避免把 A 模型的参考音频带进 B 模型
  useEffect(() => {
    setRefAudio("");
    setRefText("");
  }, [modelId]);

  const canClone = Boolean(model?.clone);

  async function upload(file: File) {
    setUploading(true);
    setError(null);
    try {
      const saved = await api.uploadVoice(file);
      setClones((list) => [saved, ...list.filter((v) => v.id !== saved.id)]);
      setRefAudio(saved.id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
      if (fileInput.current) fileInput.current.value = "";
    }
  }

  async function removeClone(id: string) {
    setError(null);
    try {
      await api.deleteVoice(id);
      setClones((list) => list.filter((v) => v.id !== id));
      if (refAudio === id) setRefAudio("");
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function run() {
    if (!model) return;
    setBusy(true);
    setError(null);
    setResult(null);
    setElapsedMs(0);
    try {
      // 第一步只是排队：立刻回来一个 job id，参数错误（空文本 / 不能克隆）这里就报
      const job = await api.synthesize({
        model: model.id,
        text,
        // 选了克隆音色就不传内置音色：参考音频优先
        voice: refAudio ? undefined : voice || undefined,
        speed,
        ref_audio: refAudio || undefined,
        ref_text: refAudio && refText.trim() ? refText.trim() : undefined,
      });
      setJobId(job.id);
      // 第二步轮询到结束：模型推理几分钟到十几分钟都行，连接不会被掐
      for (;;) {
        if (!alive.current) return;
        const now = await api.synthJob(job.id);
        setElapsedMs(now.elapsed_ms);
        if (now.state === "done") {
          if (!now.result)
            throw new Error("任务完成了但没有结果，去「生成记录」里看看");
          setResult(now.result);
          onSynthesized?.();
          return;
        }
        if (now.state === "failed") throw new Error(now.error || "合成失败");
        await new Promise((resolve) => setTimeout(resolve, 1000));
      }
    } catch (err) {
      if (alive.current)
        setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (alive.current) {
        setBusy(false);
        setJobId(null);
      }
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
          <select
            value={refAudio ? "" : voice}
            onChange={(e) => {
              setVoice(e.target.value);
              setRefAudio("");
            }}
            disabled={Boolean(refAudio)}
            title={
              refAudio
                ? "正在用克隆音色，清掉克隆音色才能切回内置音色"
                : undefined
            }
          >
            {refAudio && (
              <option value="">（用克隆音色，已忽略内置音色）</option>
            )}
            {voices.length === 0 && !refAudio && (
              <option value="">这个模型没有内置音色</option>
            )}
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

      {canClone && (
        <div className="clone">
          <div className="row">
            <label>
              克隆音色
              <select
                value={refAudio}
                onChange={(e) => setRefAudio(e.target.value)}
              >
                <option value="">不用（走上面的内置音色）</option>
                {clones.map((v) => (
                  <option key={v.id} value={v.id}>
                    {v.name}
                    {v.duration_ms
                      ? `（${(v.duration_ms / 1000).toFixed(1)}s）`
                      : ""}
                  </option>
                ))}
              </select>
            </label>

            <input
              ref={fileInput}
              type="file"
              accept=".wav,.mp3,.m4a,.flac,.ogg,.oga,.opus,.aac,.wma,.aiff,.aif,.amr,audio/*"
              style={{ display: "none" }}
              onChange={(e) => {
                const file = e.target.files?.[0];
                if (file) void upload(file);
              }}
            />
            <button
              className="btn"
              onClick={() => fileInput.current?.click()}
              disabled={uploading}
              title="上传一段 3~15 秒、干净无背景音的录音（不是 wav 会自动转成 wav）"
            >
              {uploading ? "处理中…" : "上传参考音频"}
            </button>
            {refAudio && (
              <button
                className="btn danger"
                onClick={() => void removeClone(refAudio)}
              >
                删除这条
              </button>
            )}
          </div>

          {refAudio && (
            <div className="row">
              {/* 试听：确认「现在用的到底是哪一段」，而不是导入完就只能靠名字猜 */}
              <audio
                key={refAudio}
                controls
                preload="none"
                src={api.voiceAudio(refAudio)}
              />
            </div>
          )}

          {refAudio && (
            <label>
              参考文本（这段音频说的是什么，Breeze / Qwen3-TTS 克隆必填）
              <input
                type="text"
                value={refText}
                onChange={(e) => setRefText(e.target.value)}
                placeholder="例如：这是一段用来克隆音色的参考录音。"
              />
            </label>
          )}

          <p className="muted small">
            参考音频存在数据目录的 <code>voices/</code>{" "}
            里，所有能克隆的模型共用； 3~15 秒、单人、无背景音效果最好。
          </p>
        </div>
      )}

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
          <p className="muted small">
            {jobId
              ? `任务 ${jobId} 在跑，已等待 ${formatElapsed(elapsedMs)}。`
              : "正在排队…"}
            第一次加载模型会久一点；完成后会自动出现在「生成记录」里。
          </p>
        </div>
      )}

      <div className="row row-end">
        {enabled.length === 0 && (
          <span className="muted small">
            还没有启用的模型：去「模型」页点「启用」（权重没下完就先「下载」）
          </span>
        )}
        {model && enabled.length > 0 && !isUsable(model) && (
          <span className="muted small">
            这个模型还没就绪，先去「模型」页点「下载」
          </span>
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

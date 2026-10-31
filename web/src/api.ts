import type {
  ActivateEnvResponse,
  AppEvent,
  EnvResponse,
  HistoryResponse,
  SettingsResponse,
  ModelsResponse,
  ModelInfo,
  PythonResponse,
  PythonVersionsResponse,
  SynthJob,
  VoiceFile,
  VoicesResponse,
} from "./types";

const BASE = import.meta.env.VITE_API_BASE ?? "";

async function toJson<T>(res: Response): Promise<T> {
  if (!res.ok) {
    let message = `${res.status} ${res.statusText}`;
    try {
      const body = await res.json();
      message = body?.error ?? message;
    } catch {
      /* ignore */
    }
    throw new Error(message);
  }
  return (await res.json()) as T;
}

export const api = {
  models(refresh = false): Promise<ModelsResponse> {
    return fetch(`${BASE}/api/models?refresh=${refresh}`).then(
      toJson<ModelsResponse>,
    );
  },
  model(id: string): Promise<ModelInfo> {
    return fetch(`${BASE}/api/models/${id}`).then(toJson<ModelInfo>);
  },
  prepare(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/models/${id}/prepare`, { method: "POST" }).then(
      toJson,
    );
  },
  activate(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/models/${id}/activate`, { method: "POST" }).then(
      toJson,
    );
  },
  deactivate(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/models/${id}/deactivate`, {
      method: "POST",
    }).then(toJson);
  },
  deactivateAll(): Promise<unknown> {
    return fetch(`${BASE}/api/deactivate-all`, { method: "POST" }).then(toJson);
  },
  synthesize(payload: {
    model: string;
    text: string;
    voice?: string;
    speed?: number;
    /** 克隆音色的参考音频（参考音频库里的 id） */
    ref_audio?: string;
    /** 参考音频对应的文字（Breeze / Qwen3-TTS 克隆要用） */
    ref_text?: string;
  }): Promise<SynthJob> {
    // 202 + job：合成改成了异步任务，长文本跑十几分钟也不会把 HTTP 请求挂超时
    return fetch(`${BASE}/api/synthesize`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(payload),
    })
      .then(toJson<{ job: SynthJob }>)
      .then((res) => res.job);
  },
  /** 查一个合成任务的状态（客户端轮询这个，每个请求都是毫秒级） */
  synthJob(id: string): Promise<SynthJob> {
    return fetch(`${BASE}/api/synthesize/${encodeURIComponent(id)}`)
      .then(toJson<{ job: SynthJob }>)
      .then((res) => res.job);
  },
  /** 最近的合成任务（新 → 旧） */
  synthJobs(limit = 20): Promise<SynthJob[]> {
    return fetch(`${BASE}/api/synthesize?limit=${limit}`)
      .then(toJson<{ jobs: SynthJob[] }>)
      .then((res) => res.jobs ?? []);
  },
  /** 克隆音色的参考音频库 */
  voices(): Promise<VoicesResponse> {
    return fetch(`${BASE}/api/voices`).then(toJson<VoicesResponse>);
  },
  uploadVoice(file: File, name?: string): Promise<VoiceFile> {
    const form = new FormData();
    // 第三个参数带上原始文件名，后端据此取扩展名和展示名
    form.append("file", file, name ?? file.name);
    return fetch(`${BASE}/api/voices`, { method: "POST", body: form }).then(
      toJson<VoiceFile>,
    );
  },
  /** 试听一条参考音频（直接当 <audio src> 用） */
  voiceAudio(id: string): string {
    return `${BASE}/api/voices/${encodeURIComponent(id)}/audio`;
  },
  deleteVoice(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/voices/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }).then((res) => {
      if (!res.ok && res.status !== 204) return toJson(res);
      return undefined;
    });
  },
  settings(): Promise<SettingsResponse> {
    return fetch(`${BASE}/api/settings`).then(toJson<SettingsResponse>);
  },
  /** 不传 = 不改；空字符串 = 恢复默认 */
  saveSettings(layout: {
    models_dir?: string;
    out_dir?: string;
  }): Promise<SettingsResponse> {
    return fetch(`${BASE}/api/settings`, {
      method: "PUT",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(layout),
    }).then(toJson<SettingsResponse>);
  },
  history(limit = 100): Promise<HistoryResponse> {
    return fetch(`${BASE}/api/history?limit=${limit}`).then(
      toJson<HistoryResponse>,
    );
  },
  deleteHistory(file: string): Promise<unknown> {
    return fetch(`${BASE}/api/history/${encodeURIComponent(file)}`, {
      method: "DELETE",
    }).then(toJson);
  },
  env(): Promise<EnvResponse> {
    return fetch(`${BASE}/api/env`).then(toJson<EnvResponse>);
  },
  setupEnv(model?: string, prepare = false): Promise<unknown> {
    return fetch(`${BASE}/api/env/setup`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ model, prepare }),
    }).then(toJson);
  },
  /** 切换激活的环境组（空串 = 共享环境）。 */
  activateEnv(venv: string): Promise<ActivateEnvResponse> {
    return fetch(`${BASE}/api/env/activate`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ venv }),
    }).then(toJson<ActivateEnvResponse>);
  },
  python(refresh = false): Promise<PythonResponse> {
    return fetch(`${BASE}/api/python?refresh=${refresh}`).then(
      toJson<PythonResponse>,
    );
  },
  pythonVersions(): Promise<PythonVersionsResponse> {
    return fetch(`${BASE}/api/python/versions`).then(
      toJson<PythonVersionsResponse>,
    );
  },
  pythonInstall(version: string): Promise<unknown> {
    return fetch(`${BASE}/api/python/install`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ version }),
    }).then(toJson);
  },
  pythonRemove(version: string): Promise<unknown> {
    return fetch(`${BASE}/api/python/remove`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ version }),
    }).then(toJson);
  },
  pythonSelect(path: string | null): Promise<unknown> {
    return fetch(`${BASE}/api/python/select`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ path }),
    }).then(toJson);
  },
  pythonRecreate(model?: string): Promise<unknown> {
    return fetch(`${BASE}/api/python/recreate`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ model }),
    }).then(toJson);
  },
  probe(repo: string, refresh = false): Promise<unknown> {
    return fetch(`${BASE}/api/hub/${repo}?refresh=${refresh}`).then(toJson);
  },
  audioUrl(url: string): string {
    return `${BASE}${url}`;
  },
};

/** 订阅 SSE 事件流，返回取消函数。 */
export function subscribeEvents(onEvent: (ev: AppEvent) => void): () => void {
  const source = new EventSource(`${BASE}/api/events`);
  const handler = (e: MessageEvent) => {
    try {
      onEvent(JSON.parse(e.data) as AppEvent);
    } catch {
      /* ignore malformed */
    }
  };
  source.addEventListener("event", handler as EventListener);
  source.onmessage = handler;
  source.onerror = () => {
    /* 浏览器会自动重连 */
  };
  return () => source.close();
}

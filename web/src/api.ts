import type {
  AppEvent,
  EnvResponse,
  HistoryResponse,
  SettingsResponse,
  ModelsResponse,
  ModelInfo,
  PythonResponse,
  PythonVersionsResponse,
  SynthResponse,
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
    return fetch(`${BASE}/api/models?refresh=${refresh}`).then(toJson<ModelsResponse>);
  },
  model(id: string): Promise<ModelInfo> {
    return fetch(`${BASE}/api/models/${id}`).then(toJson<ModelInfo>);
  },
  prepare(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/models/${id}/prepare`, { method: "POST" }).then(toJson);
  },
  activate(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/models/${id}/activate`, { method: "POST" }).then(toJson);
  },
  deactivate(id: string): Promise<unknown> {
    return fetch(`${BASE}/api/models/${id}/deactivate`, { method: "POST" }).then(toJson);
  },
  deactivateAll(): Promise<unknown> {
    return fetch(`${BASE}/api/deactivate-all`, { method: "POST" }).then(toJson);
  },
  synthesize(payload: {
    model: string;
    text: string;
    voice?: string;
    speed?: number;
  }): Promise<SynthResponse> {
    return fetch(`${BASE}/api/synthesize`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(payload),
    }).then(toJson<SynthResponse>);
  },
  settings(): Promise<SettingsResponse> {
    return fetch(`${BASE}/api/settings`).then(toJson<SettingsResponse>);
  },
  /** 不传 = 不改；空字符串 = 恢复默认 */
  saveSettings(layout: { models_dir?: string; out_dir?: string }): Promise<SettingsResponse> {
    return fetch(`${BASE}/api/settings`, {
      method: "PUT",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(layout),
    }).then(toJson<SettingsResponse>);
  },
  history(limit = 100): Promise<HistoryResponse> {
    return fetch(`${BASE}/api/history?limit=${limit}`).then(toJson<HistoryResponse>);
  },
  deleteHistory(file: string): Promise<unknown> {
    return fetch(`${BASE}/api/history/${encodeURIComponent(file)}`, { method: "DELETE" }).then(toJson);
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
  python(refresh = false): Promise<PythonResponse> {
    return fetch(`${BASE}/api/python?refresh=${refresh}`).then(toJson<PythonResponse>);
  },
  pythonVersions(): Promise<PythonVersionsResponse> {
    return fetch(`${BASE}/api/python/versions`).then(toJson<PythonVersionsResponse>);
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

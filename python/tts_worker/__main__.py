"""worker 入口。

两种用法：
  python -m tts_worker serve --engine kokoro --model-id kokoro-82m --out-dir ./out
  python -m tts_worker synth --engine kokoro --text "你好" --out out.wav
"""

from __future__ import annotations

import argparse
import json
import sys
import traceback
from typing import Any, Dict, List, Optional

from . import protocol
from .base import Config, EngineError
from .engines import create

DEFAULT_VOICES: List[Dict[str, Any]] = [{"id": "default", "name": "默认音色"}]


def parse_args(argv: List[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(prog="tts_worker")
    sub = parser.add_subparsers(dest="command", required=True)

    def add_common(p: argparse.ArgumentParser) -> None:
        p.add_argument("--model-id", default="")
        p.add_argument("--model-name", default="")
        p.add_argument("--engine", required=True)
        p.add_argument("--repo", default="")
        p.add_argument("--sample-rate", type=int, default=24000)
        p.add_argument("--voices", default="[]", help="JSON 数组：说话人列表")
        p.add_argument("--options", default="{}", help="JSON 对象：引擎参数")
        p.add_argument("--cache-dir", default="")
        p.add_argument("--out-dir", default="")

    serve = sub.add_parser("serve", help="以 JSONL 协议服务模式运行")
    add_common(serve)

    synth = sub.add_parser("synth", help="一次性合成（调试用）")
    add_common(synth)
    synth.add_argument("--text", required=True)
    synth.add_argument("--voice", default=None)
    synth.add_argument("--speed", type=float, default=1.0)
    synth.add_argument("--out", default="out.wav")
    synth.add_argument("--extra", default="", help="JSON 对象：额外参数（ref_audio / ref_text）")

    info = sub.add_parser("info", help="打印引擎信息")
    add_common(info)

    return parser.parse_args(argv)


def build_config(args: argparse.Namespace) -> Config:
    try:
        voices = json.loads(args.voices)
        if not isinstance(voices, list):
            voices = DEFAULT_VOICES
    except json.JSONDecodeError:
        voices = DEFAULT_VOICES
    try:
        options = json.loads(args.options)
        if not isinstance(options, dict):
            options = {}
    except json.JSONDecodeError:
        options = {}

    return Config(
        model_id=args.model_id,
        model_name=args.model_name or args.model_id,
        engine=args.engine,
        repo=args.repo,
        sample_rate=args.sample_rate,
        voices=voices,
        options=options,
        cache_dir=args.cache_dir,
        out_dir=args.out_dir,
    )


def cmd_serve(args: argparse.Namespace) -> int:
    protocol.install_stdout_guard()
    cfg = build_config(args)
    protocol.log(f"worker 启动：engine={cfg.engine} model={cfg.model_id}")

    try:
        engine = create(cfg)
    except EngineError as exc:
        protocol.log(str(exc), "error")
        return 2

    def handle(req: Dict[str, Any]) -> bool:
        """返回 False 表示退出循环。"""
        cmd = req.get("cmd")
        rid = req.get("id")
        if cmd == "load":
            info = engine.load() or {}
            protocol.result(
                rid,
                voices=info.get("voices") or engine.voices(),
                sample_rate=info.get("sample_rate", cfg.sample_rate),
                info=info,
            )
        elif cmd == "prefetch":
            info = engine.prefetch() or {}
            info.pop("ok", None)
            protocol.result(rid, **info)
        elif cmd == "voices":
            protocol.result(rid, voices=engine.voices())
        elif cmd == "info":
            protocol.result(rid, info=engine.info())
        elif cmd == "synthesize":
            text = (req.get("text") or "").strip()
            if not text:
                raise EngineError("文本为空")
            out_path = cfg.out_path()
            extra = req.get("extra")
            if not isinstance(extra, dict):
                extra = None
            data = engine.synthesize(
                text=text,
                voice=req.get("voice"),
                speed=float(req.get("speed") or 1.0),
                out_path=out_path,
                extra=extra,
            )
            protocol.result(rid, **data)
        elif cmd == "shutdown":
            protocol.result(rid, ok=True)
            return False
        else:
            raise EngineError(f"未知命令: {cmd}")
        return True

    keep_running = True
    for req in protocol.read_requests(sys.stdin):
        if not keep_running:
            break
        try:
            keep_running = handle(req)
        except EngineError as exc:
            protocol.error(req.get("id"), str(exc))
        except Exception as exc:  # 兜底：不让进程崩掉
            protocol.error(req.get("id"), f"{type(exc).__name__}: {exc}")
            protocol.log(traceback.format_exc(), "error")

    try:
        engine.shutdown()
    except Exception:
        pass
    protocol.log("worker 退出")
    return 0


def cmd_synth(args: argparse.Namespace) -> int:
    cfg = build_config(args)
    engine = create(cfg)
    engine.load()
    data = engine.synthesize(
        text=args.text,
        voice=args.voice,
        speed=args.speed,
        out_path=args.out,
        extra=json.loads(args.extra) if args.extra else None,
    )
    print(json.dumps(data, ensure_ascii=False, indent=2))
    return 0


def cmd_info(args: argparse.Namespace) -> int:
    cfg = build_config(args)
    engine = create(cfg)
    print(json.dumps(engine.info(), ensure_ascii=False, indent=2))
    return 0


def main(argv: Optional[List[str]] = None) -> int:
    args = parse_args(argv if argv is not None else sys.argv[1:])
    if args.command == "serve":
        return cmd_serve(args)
    if args.command == "synth":
        return cmd_synth(args)
    if args.command == "info":
        return cmd_info(args)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())

"""TTS Manager 内置 worker。

由 Rust 侧以 `python -m tts_worker serve ...` 启动，通过 stdout/stdin 的
JSONL 协议通信。每个模型一个进程，方便“切换模型”时彻底释放显存/内存。
"""

__version__ = "0.1.0"

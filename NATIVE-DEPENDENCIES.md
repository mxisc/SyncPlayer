# 运行依赖

SyncPlayer 使用以下原生组件。源码仓库不包含这些二进制文件和模型，构建及打包前需放入对应目录。

| 组件 | 目录与主要文件 | 获取来源 |
| --- | --- | --- |
| MPV | `runtime/mpv/mpv.exe` | [Windows 构建](https://github.com/shinchiro/mpv-winbuild-cmake/releases)；也可运行 `runtime/install-mpv.ps1`（需要 7-Zip） |
| FFmpeg / ffprobe | `runtime/ffmpeg/ffmpeg.exe`、`ffprobe.exe` | [FFmpeg 下载](https://ffmpeg.org/download.html)、[Gyan Windows 构建](https://www.gyan.dev/ffmpeg/builds/) |
| Whisper.cpp | `runtime/whisper/whisper-cli.exe` 及同包 CPU DLL | [v1.9.2 Windows CPU x64](https://github.com/ggml-org/whisper.cpp/releases/tag/v1.9.2) |
| Whisper.cpp CUDA 加速（可选） | `runtime/whisper/cuda/` 下的 `whisper-cli.exe` 和同包 DLL | [v1.9.2 Windows CUDA 12.4 x64](https://github.com/ggml-org/whisper.cpp/releases/download/v1.9.2/whisper-cublas-12.4.0-bin-x64.zip) |
| Whisper small 模型 | `runtime/models/ggml-small.bin` | [模型下载](https://huggingface.co/ggerganov/whisper.cpp/blob/main/ggml-small.bin) |

模型 SHA256：`1be3a9b2063867b937e64e2ec7483364a79917e157fa98c5d94b5c1fffea987b`。

Whisper.cpp 的 CPU 后端 DLL 应与 `whisper-cli.exe` 放在同一目录。将模型许可证保存为 `runtime/models/LICENSE-whisper.txt`，以供打包使用。

如需 NVIDIA 加速，将 CUDA 压缩包中 `Release` 目录下的 `whisper-cli.exe` 和 DLL 放入 `runtime/whisper/cuda/`，保留原有 CPU 目录。两者共用同一个 `ggml-small.bin`。识别优先使用 CUDA，缺少 CUDA 组件或运行出错时回退到 CPU。诊断日志中 `subtitle.recognition.backend` 的 `cuda` 字段记录该段识别使用的后端。

分发时保留各组件随附的许可证和版权说明。Whisper.cpp 使用 MIT 许可证；模型许可证见 [Whisper LICENSE](https://github.com/openai/whisper/blob/main/LICENSE)。FFmpeg 与 MPV 按所使用构建的许可证要求分发。

绿色发行包默认内置核心播放器、FFmpeg、Whisper.cpp（CPU）及 x64 Visual C++ 运行库；语音模型（约 465 MB）与可选 NVIDIA CUDA 加速包（约 640 MB）可在软件「字幕翻译」内一键下载并自动校验安装，也可以按上表手动放入对应目录。打包脚本默认不打入模型与 CUDA 组件，如需离线全量打包可附加 `-IncludeModel -IncludeCuda`。

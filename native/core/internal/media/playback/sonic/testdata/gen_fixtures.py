"""生成声音向量的 Go 测试夹具（需要 essentia-tensorflow、onnxruntime、numpy）。

用法：python gen_fixtures.py <模型目录> <输出目录>
输出：
  signal.f32        6 秒 16 kHz 单声道合成信号（扫频正弦 + 确定性伪噪声 + 0.5 秒静音段），float32 小端
  mel.f32           Essentia FrameCutter(512, 256，默认参数) + TensorflowInputMusiCNN 的梅尔帧，帧数 × 96
  embedding.f32     以上梅尔按 128 帧一片、步长 62（discard）切片，ONNX 推理后各片 embeddings 的平均，1280 维
  meta.json         形状、参数、模型 sha256，以及 Essentia 官方 TF 流程向量与 embedding.f32 的余弦
"""
import hashlib
import json
import os
import sys

import numpy as np
import essentia.standard as es
import onnxruntime as ort

SR = 16000
FRAME, HOP, BANDS = 512, 256, 96
PATCH, PATCH_HOP, DIM = 128, 62, 1280


def lcg_noise(n, seed=12345):
    # 与 Go 测试可复现的伪噪声：32 位 LCG（Numerical Recipes 常数），映射到 [-1, 1)
    out = np.empty(n, dtype=np.float64)
    x = seed
    for i in range(n):
        x = (1664525 * x + 1013904223) & 0xFFFFFFFF
        out[i] = x / 2147483648.0 - 1.0
    return out


def signal():
    t = np.arange(int(SR * 6)) / SR
    f0, f1, dur = 100.0, 4000.0, 6.0
    phase = 2 * np.pi * f0 * dur / np.log(f1 / f0) * (np.exp(t / dur * np.log(f1 / f0)) - 1)
    x = 0.5 * np.sin(phase) + 0.05 * lcg_noise(len(t))
    x[int(SR * 2.5):int(SR * 3.0)] = 0.0  # 静音段，覆盖全零帧
    return x.astype(np.float32)


def main():
    model_dir, out = sys.argv[1], sys.argv[2]
    os.makedirs(out, exist_ok=True)
    x = signal()
    mel_alg = es.TensorflowInputMusiCNN()
    frames = es.FrameCutter(frameSize=FRAME, hopSize=HOP)
    mel = []
    # 标准模式 FrameCutter 每次调用返回下一帧，返回空数组表示结束
    fc = es.FrameCutter(frameSize=FRAME, hopSize=HOP)
    while True:
        f = fc(x)
        if len(f) == 0:
            break
        mel.append(mel_alg(f))
    mel = np.array(mel, dtype=np.float32)

    onnx_path = os.path.join(model_dir, "discogs-effnet-bsdynamic-1.onnx")
    opts = ort.SessionOptions()
    opts.intra_op_num_threads = 1
    sess = ort.InferenceSession(onnx_path, opts, providers=["CPUExecutionProvider"])
    starts = range(0, len(mel) - PATCH + 1, PATCH_HOP)
    patches = np.stack([mel[s:s + PATCH] for s in starts]).astype(np.float32)
    emb = sess.run(["embeddings"], {"melspectrogram": patches})[0].mean(axis=0).astype(np.float32)

    tf = es.TensorflowPredictEffnetDiscogs(graphFilename=os.path.join(model_dir, "discogs-effnet-bs64-1.pb"),
                                           output="PartitionedCall:1")(x).mean(axis=0)
    cos = float(np.dot(emb, tf) / np.linalg.norm(emb) / np.linalg.norm(tf))

    x.astype("<f4").tofile(os.path.join(out, "signal.f32"))
    mel.astype("<f4").tofile(os.path.join(out, "mel.f32"))
    emb.astype("<f4").tofile(os.path.join(out, "embedding.f32"))
    meta = {
        "sample_rate": SR, "samples": int(len(x)),
        "frame_size": FRAME, "hop_size": HOP, "bands": BANDS, "frames": int(len(mel)),
        "patch_size": PATCH, "patch_hop": PATCH_HOP, "patches": int(len(patches)), "embedding_dim": DIM,
        "model": "discogs-effnet-bsdynamic-1.onnx",
        "model_sha256": hashlib.sha256(open(onnx_path, "rb").read()).hexdigest(),
        "cosine_vs_essentia_tf_pipeline": round(cos, 6),
        "essentia_version": __import__("essentia").__version__,
        "onnxruntime_version": ort.__version__,
    }
    json.dump(meta, open(os.path.join(out, "meta.json"), "w"), indent=2)
    print(json.dumps(meta, indent=2))


if __name__ == "__main__":
    main()

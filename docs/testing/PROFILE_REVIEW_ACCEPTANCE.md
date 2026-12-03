# 剖面浏览与对比验收

在 Windows 仓库根目录执行（只用合成資料，无私有算法依赖；候选构建使用工作区外的新目录）：

```powershell
go test ./cmd/limage ./internal/display -count=1 -run 'TestProfile|TestSectionViewport|TestDisplayEditorAmplitude|TestCompareNumericalExportDefaultFilteredPreservesSourceHeaders' -v
go test ./cmd/limage -run '^$' -bench 'BenchmarkProfileCachedPanWindows|BenchmarkProfileCompareCachedOpacity' -benchtime=250ms -benchmem -count=3
go test ./... -count=1
git diff --check
go test -c -o <candidate-dir>/limage.profile.windows.test.exe ./cmd/limage
go build -trimpath -ldflags='-s -w -H=windowsgui' -o <candidate-dir>/SeisForgeStudio_profile_compare_x64.exe ./cmd/limage
```

如需桌面夹具，先创建空目录并把 `SEISFORGE_PROFILE_FIXTURE_DIR` 指向该目录，再运行 `go test ./cmd/limage -count=1 -run '^TestProfileReviewAbsoluteExportAndMarker$' -v`。输出 `ProfileQA_A.sgy`、`ProfileQA_B.sgy` 和 `ProfileQA_B_SameArrival.sgy`，不会覆盖现有文件。完成后清除环境变量，正常运行全量测试不保留夹具。

| 核查 | 预期与可复跑证据 |
| --- | --- |
| 距离/时间 | 首道 0 m、20 m 道距、dt=2 ms：2–4 km 取到 XL 284–384（101 道），1000–1400 ms 取 201 点；仅纵向 1100–1300 ms 取 101 点且 X 不变。另测斜拖、边界、历史、96/120/144 DPI 的比例换算。`TestSectionViewport…`、`TestProfileNavigation…` |
| 色标与读数 | −2000、−1000、0、1000、2000 及一缺测，`M=1000`：有效数 5、峰值 2000，严格低/高各 20%、覆盖 60%。原始读数仍为 2000；空值和真实零值区分。`TestProfileAmplitude…`、`TestDisplayEditorAmplitude…` |
| 同位、配准与钉点 | A/B 在 1200 ms 同振幅；弱反射在 1212/1214 ms 时，钉点读到先正后负的 A−B。B 首时刻改为 904 ms 但反射仍在 1212 ms 时残差全零。补测乱序、局部 B、缺道和不能精确重合的采样网格。`TestProfileCompare…`、`TestProfileReviewPinned…` |
| SEG-Y 独立回读 | A、B、差两组共六份输出，每份 101 × 201，IL 1870、XL 284–384、Delay 1000 ms、dt 2000 µs。直接用大端卷头/道头和 IEEE 样值字节断言全部样点，不使用生产 Reader 解码输出；另跑已有滤波剖面保留源卷头/道头的测试。`TestProfileReviewAbsoluteExportAndMarker` |
| 已缓存操作 | 100 次切换显示方式及 A/B/C，没有更换 B、快照或任务版本。缓存栅格合成与平移基准只量 CPU/GDI 处理，不代表实际屏幕帧间隔。桌面帧间隔和松手到清晰图另看“复位视图”右键里的“上次拖动性能”。 |

桌面验收顺序：打开 A、选择 Inline 1870 并进入 Compare；加载 B；确认“显示大小”中用 2–4 km、1000–1400 ms；选择仅纵向放大、斜拖、回到上个视图；右击“比”分别检查 A/B/C 标签、卷帘、透明度和 A 波形叠 B；旋回相同物理点，核对钉点读数、单道/频谱及实际导出。保持原缩放模式重复确认 100%、125%、150% 显示设置。合成夹具由独立时间公式生成，不是实测地震资料。

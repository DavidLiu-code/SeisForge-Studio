# 叠后属性提取：回归证据

使用 `go run ./cmd/attribute-fixture -out <空的验收目录>` 生成确定性资料。桌面夹具 A 为 499 道，每道 501 样点，800–1800 ms，2 ms；B 的起时为 804 ms，振幅为对应物理时间的 0.5 倍。资料含缺道、有效零道、局部非有限样值和缺少的解释点。测试不需要私有模块。

| 场景 | 实测 | 证据 |
| --- | --- | --- |
| 2 振幅、25 Hz 正弦，2 ms 采样 | 中段包络最大误差 0.018207，相位误差 0.508564°，频率误差 0.219086 Hz；20 样点周期 RMS 与 √2 的误差 < 4e−15 | `go test ./internal/attribute -count=1 -v` |
| 相同及 0.5 倍输入、读回 SEG-Y | 共同有效样点的相同输入差为零；0.5 倍 RMS、包络按共同标度保持 0.5 倍。独立回读 3 道 × 151 样点、900 ms 起时、2 ms；核对了乱序 B 的真实几何、缺测、有效零 | `go test ./cmd/limage -run '^TestAttributeWindowsPhysicalReadbackAndComparison$' -count=1 -v` |
| 取消、过期来源、掩码及层位边界 | 覆盖非法窗、缺层位、部分无效、错时起点、来源替换和内置取消。原生窗口专项与数值测试分别执行 | `go test ./cmd/limage -run '^TestAttribute' -count=1 -v` |
| Windows 桌面：薄层放大、RMS、双联／波形融合、单道、返回 | 保持 IL 1872、XL 445–486、1080–1490 ms。选点 XL 474 @ 1276 ms，输入振幅 −0.649651，RMS 0.772464；原道窗 1266–1284 ms，共 10 个有效样点 | 桌面证据：`02_Input_Attribute_Fusion.png`、`03_RMS_Trace_Gate_Actual.png` |
| Windows 桌面：导入层位、整网格沿层 RMS、CSV、点图定位 | 计算 499 道约 6 ms（程序任务计时），CSV 499 行、498 个有效值。选择 IL 1873／XL 475 后切换原始剖面并打开该道：1276–1292 ms，9 点，RMS 0.8152472327706348 | `04_Along_Horizon_Map_Pick.png`、`05_Along_Horizon_Original_Trace.png` 和正式导出的 CSV |

桌面导出的 CSV 另外用大端 IEEE float32 直接解码源文件并独立计算 `sqrt(Σx²/N)`：IL/XL `1870/400`、`1872/474`、`1873/475` 的结果分别为 `0.8338734092727104`、`0.8032754308394601`、`0.8152472327706347`，最大绝对误差 `1.11e−16`。

101 道 × 2001 输入样点、每道 201 输出样点的滑动 RMS 后端基准约 2.14 ms／次；缓存位置查找约 93 ns／次，缓存翻看键查找约 26 ns／次。这些不是包含磁盘冷启动、Windows 绘制或人工操作的端到端时间。

未逐项实测 Windows 桌面的固定比例滚动条、DPI 矩阵、双源属性翻看、二维沿线窗口及所有融合组合。当前公开工作树没有完整层位管理器和可验证的原域／拉平域逐道变换，层位由属性窗口通过现有文本格式导入，不能声称完成跨域联动。发布、真实资料及其他工作树不在本次验收范围。

## 属性稳定布局、标注、曲率和三维定位增量

以上桌面证据来自首版属性候选程序，不代表本节新版验收。新版在 Windows amd64 上执行：

| 检查 | 实测与判定 | 复跑入口 |
| --- | --- | --- |
| 频率 → RMS → 相位 → 曲率 → 频率，连续 20 轮 | 940/1930/2170 像素宽，96/144 DPI，单／双／三联；含负值、科学计数法、长单位和显隐。所有面板四边与三个数据锚点漂移均为 0 px（通过） | `TestAttributeStableLayoutAndAnchorsTwentySwitches` |
| 属性 A/B/融合的矩形、椭圆、移动、调整、裁剪、重开 | 原生隐藏 HWND 上通过鼠标捕获、四向拖绘、撤销重做、跨测线隔离、标注文档回读及 BMP 包含／不包含标注的像素对照。旧候选版在实际桌面复现拖动后无矩形；新版未完成桌面验收 | `TestSectionAnnotation` |
| 自动倾角：恒振幅倾斜平面 | 结构极值约 +2.19e−18 / −1.93e−18 ms/m²，振幅曲率为 0；预期均为 0（通过） | `TestVolumeReflectorCurvatureSeparatesTimingAndAmplitude` |
| 自动倾角：弯曲时间面、恒振幅 | 结构 +0.01073212281 / −0.005176567257 ms/m²；振幅曲率 0。与解析值容差 1e−9（通过） | 同上 |
| 自动倾角：倾斜时间面、混合项二次振幅 | 结构近零，振幅 +0.002363330765 / −0.001963330765 振幅/m²。在 IL/XL 分别为 30/20 m、一个真实缺道的样例上通过 | 同上；混合项单独断言见 `TestVolumeStructuralAndSignedAmplitudeCurvatureFollowSamePhase` |
| 层位引导：实际 XY 结构和振幅 | 有符号结构 +0.01 / −0.02 ms/m²；有符号振幅 +0.01 / −0.0075 振幅/m²（解析对照及 CSV 回读通过）；纯拟合的异距混合项断言容差 1e−12 | `TestAttributeWindowsSpatialCurvatureUsesSignedHessianAndMeasuredXY`、`TestHorizonCurvatureMetricMixedAndMissing` |
| 预览、整网格和正交局部窗 | 同一小体比较 210 个有效样点及对应缺测，前后时间块、空间块和正交窗差异均低于 1e−12（通过） | `TestAttributeWindowsSpatialSelectAndWholeOverlapHasNoSeams` |
| 三向同点与缺道 | 乱序道、IL 步长 2、XL 步长 5、非零起始时间；三向命中、读数及纹理均为 IL702/XL105、820 ms、物理道 5、输入 5、RMS 5。IL702/XL100 缺道不借值（自动测试通过） | `TestAttributeVolumeThreeOrthogonalPicksAndTexture` |

Windows 本机测得相干后台预览约 7.96 ms／次（5×5×121 合成体、305 个请求输出点，24 ms 窗），已有缓存的翻看查找约 25.83 ns／次（101 道×351 样点，800×400 栅格，0 alloc/op）。这两项不含 GDI 重绘或用户交互；未测真实大体端到端延迟。

未验收：新候选程序实际桌面的两属性截图对照、手拖滚动条后保存及重开、实际系统 150% DPI、三维窗口人工点击。Computer Use 的新候选程序启动授权没有完成。此分支未接入工程自动恢复标注、未经核验的深度域/拉平变换，以及双来源或沿层统计的三维体纹理；沿层平面图与原剖面定位仍使用已有入口。

```powershell
go test ./internal/attribute -run 'Test(HorizonCurvature|VolumeReflector|VolumeStructural)' -count=1 -v
go test ./cmd/limage -run 'Test(AttributeStableLayout|SectionAnnotation|AttributeWindowsSpatial|AttributeVolumeThreeOrthogonal)' -count=1 -v
go test ./cmd/limage -run '^$' -bench 'BenchmarkAttribute(WindowsSpatialPreview|ViewRasterCachedFlip)' -benchtime=500ms -count=1 -benchmem
go test ./... -count=1
git diff --check
```

## 「比／属」统一回归（Windows amd64，本轮）

现有 `Synthetic_DisplaySize_101tr_2ms.sgy` 独立卷头读回：836244 字节，IEEE 32 位，101 道 × 2001 样点，dt=2000 μs，Delay=0 ms，IL 1870，XL 400–500。没有把截图上的数字写入解析或计算规则。

| 检查 | 实测 | 结果及复跑入口 |
| --- | --- | --- |
| 紧凑与稳定布局 | 1930×977、96 DPI 的双联绘图区为 `54,144–864,931`／`1012,144–1822,931`，双联和三联相邻图间均为 148 px。旧布局静态留白为 200 DIP（旧计算规则，不是旧候选桌面量测）。96/144 DPI、三个窗口宽度、单／双／三联连续切换 20 轮，绘图区、预留色标槽和三个锚点位移为 0。 | 通过；`TestAttributeStableLayoutAndAnchorsTwentySwitches`、`TestAttributeCompareComponentsAndTightFixedPitch` |
| 固定比例与 B/C 色标 | 3 道/cm、16 cm/s 在两种 DPI、双联／三联的理论像素间距误差低于 1e−10 px；默认 C 跟随 B 映射，显式编辑 C 不会改变 B。 | 通过（布局和映射测试）；`TestAttributeCompareComponentsAndTightFixedPitch`、`TestAttributeFusionMappingFollowsBUntilEdited` |
| 三维选定范围，原始／属性双联与融合 | 17×21×501 合成体，IL/XL 步长 3/5，名义起点 800 ms，含道头时移、乱序和缺道。两侧三个正交方向命中 IL1024 / XL2050 / 1240 ms，原始振幅和 RMS 均为 38；另断言融合像素、无效位置、过期请求、显示缓存不扩张正式导出范围。 | 通过（数值、切片和隐藏原生窗口）；`TestAttributeVolumeSelectedRangeLinkedSplitAndFusion` |
| 属性浮窗 | 隐藏 HWND 通过保留草稿、窗口位置及成功／失败／取消状态、结果拒绝过期发布。 | 通过；`TestAttributeDialogNativeCompletionKeepsWindowAndNextDraft` |
| 单道拖框与空闲稳定 | 隐藏 HWND：拖动一次复用底图绘制临时选框一次，松手提交视窗及重建底图各一次。结束后静置 5 秒，绘图、底图重建、视窗提交、分析任务和 SEG-Y 道读取均为 0。 | 通过；`TestTraceGraphNativeCaptureAndIdlePaint` |
| 二维双击及标注 | 自动断言普通双击／Ctrl 双击路由，绘图区外不打开单道，标注工具优先；隐藏 HWND 验证标注交互及 BMP 输出有／无标注。 | 通过（路由与隐藏窗口；未在桌面逐项点击）；`TestPoststackDoubleClickRoutesOnlyPlotAndReservedCtrlGesture`、`TestSectionAnnotationAttributeNativeGesturesAndBMP` |
| 桌面交互和证据 | 候选程序的 Computer Use 应用授权超时。 | 未验收：真实双／三联与三维窗口截图、实际系统缩放和滚动、显示切换与鼠标手势录屏、目视 tooltip 与窗口最大化/还原。未使用旧截图或自动测试代替。 |

本分支仍不提供未经验证的原域／拉平域变换或深度域三维属性重投影；双源属性与沿层标量不当作三维连续采样体。图形输出采用原有渲染和导出入口，原地震 B 不由属性结果替换。

```powershell
go test ./cmd/limage -run 'Test(AttributeStableLayout|AttributeCompareComponents|AttributeFusionMapping|AttributeDialog|AttributeVolume|PoststackDoubleClick|TraceGraphNative|SectionAnnotation)' -v -count=1
go test ./... -count=1
git diff --check
go test -c -o <输出目录>/limage_unified_r2.windows.test.exe ./cmd/limage
go build -trimpath -ldflags='-s -w -H=windowsgui' -o <输出目录>/SeisForgeStudio_compare_attribute_unified_r2_x64.exe ./cmd/limage
```

本轮全量 Go 测试、差异检查和 Windows 测试／GUI 构建通过。候选文件 PE machine `0x8664`，Subsystem `2`，SHA-256 `83076368C8E61982DAF6B90BE859FD4020FF056B8A5030A3C230E439ABD942CF`。

## Windows 实机反馈后的修订（r3）

原 r2 桌面复现：`SyntheticAttributesA.sgy` 的体属性计算完成（499 道）后，从二维属性对比直点「体」时，三维 IL／XL／T 仍显示 `-`，图面空白；先进入普通三维再选择已算属性可以显示。二维色标标题和三维属性双联标题也有裁切。以下 r3 结果是自动化证据，不替代桌面实测。

| 检查 | 实测 |
| --- | --- |
| 直接打开三维、数据身份与返回 | 隐藏原生 HWND：二维 A 的工作区里选择物理 B 来源上的属性后，直接「体」进入 B 的三维工作区，保留已确认的 XL 字节 21，三个切片都在钉点 IL803／XL110／820 ms 就绪；关闭返回原二维属性。源文件变化时不切换工作区。 |
| 后台结果生命周期 | 故意让过期任务在新任务之后提交：新结果保留；关闭释放未接收的 Reader；复用窗口句柄不会接收旧实例结果。 |
| 二维色标／纵轴、三维标题带 | 实际 Win32 GDI DIB 测试覆盖 96／120／144 DPI、宽 940／1930 px，长标题与长单位完整显示，纵轴文字字形距左边界 5–17 px。连续切换属性的绘图区及三个锚点漂移为 0；三维标题带位于状态栏与绘图区之间，绘制与命中共用边界。 |

```powershell
go test ./cmd/limage -count=1 -v -run 'Test(AttributeDecorationsFitNativeGDI|AttributeStableLayoutAndAnchorsTwentySwitches|AttributeVolumeOpenUsesWorkspaceGeneration|VolumePrepareMailboxKeepsLatestAndReleasesClosedOwner|AttributeVolumeSplitKeepsEqualRectangles)'
go test ./... -count=1
git diff --check
```

Windows 测试与 GUI 构建通过；`SeisForgeStudio_compare_attribute_desktop_fix_r3_x64.exe`：PE machine `0x8664`，Subsystem `2`，SHA-256 `B4D162F2C9732AAEFA54BE9834737D844C0943264E725B91208E7047C0C77504`。在默认临时目录限制路径句柄访问的沙箱中，改用可写工作区下的测试临时目录后，全量测试通过。

## 扩大桌面回归：绝对时间差、B 来源及三维平铺（r4–r5）

同一确定性 A/B 夹具：A 从 800 ms 开始，B 从 804 ms 开始，dt 均为 2 ms。源文件只读，旧候选也保留。普通三联此前仍沿用“首样点起时相同”的旧门槛，同位对比和数值导出则已使用物理时钟；修复后普通三联复用物理时钟校验及样点交集。采样间隔不同或不是整数样点偏移时仍拒绝直接相减。不重采样，不填补缺道或无效样点。属性单道现在以冻结的实际来源标注，而不是用存储槽推断 A/B；三维属性平铺为各切片预留独立刻度空间，属性名保留在组标题及色标上。

| 验收 | 预期和实测 | 证据文件 |
| --- | --- | --- |
| 普通「比」，B 未加载／A+B／A+B+差 | 通过（r4 桌面）：B 未加载时 A 仍可见、B 有明确占位；加载错开 4 ms 的 B 后可显示双联和差值。IL1872／XL475 的 1280 ms 样值为 −0.21291960775852203，与实际导出一致。 | `01_compare_B_empty.jpg`、`02_ordinary_three_panel_aligned_residual.jpg` |
| 普通差值 SEG-Y 导出 | 通过（r4 桌面＋独立字节回读）：100 道 × 499 点，t0=804 ms、末点 1800 ms、dt=2 ms；230,400 字节，49,894 个有限值误差为 0，6 个 NaN、有效零道和真实缺道均保留。与旧候选的同范围数值导出逐字节一致。 | `03_residual_export_verified_by_app.jpg`、`R4_residual_export_readback.md` |
| B 来源单道与属性体 | 通过（r4 桌面＋独立字节回读）：物理道号、复选框和图例标为 B；IL1873／XL475／1280 ms 的输入与包络显示为 0.85、0.850974。保存的 B 包络体 499×501，804–1804 ms，249,969 个有限值与独立离散 Hilbert 参考的 float32 结果完全一致。 | `04_B_volume_envelope_completed.jpg`、`05_B_trace_role_anchor_and_envelope.jpg`、`R4_residual_export_readback.md` |
| 三维属性平铺与同点联动 | 通过（r5 桌面）：输入／属性双联的六幅切片标题及首尾坐标可读，轴数字不覆盖相邻图。点击属性时间切片，切到 IL1873／XL475／1300 ms，两组正交视图和十字线同步。屏幕显示输入 −0.0948809、包络 0.0972039；独立从源及 r5 保存的 IEEE32 体文件字节回读为 −0.09488093852996826、0.09720392525196075，均为同一真实道的零基样点 250。正式体计算界面计时 8 ms，未含保存和渲染。 | `07_r5_flat_all_three_titles.jpg`、`08_r5_flat_time_slice_readout.jpg` |

平铺回归自动覆盖 96／120／144 DPI；实际桌面未切换并复测所有系统 DPI，未在大体或私有模块上压测。透视模式极端 120° FOV 的外侧刻度仍可能贴边，此轮修复针对平铺，不将透视视图标记为通过。r4 桌面个别快速切线帧曾短暂显示局部时间刻度再恢复绝对时窗；本轮未验证此过渡在 r5 中是否完全消失。

```powershell
go run ./cmd/attribute-fixture -out <空的验收目录>
go test ./cmd/limage -count=1 -v -run 'Test(OrdinaryCompareDifference|AttributeTraceShowsSelectedProvenance|AttributeVolumeFlatLayout|AttributeVolumeThreeOrthogonal|AttributeVolumeSelectedRange|CompareNumericalExportDefaultFilteredPreservesSourceHeaders|VolumeResidualRenderMatchesExportClockAndGeometry)'
go test -json ./... -count=1
git diff --check
go test -c -o <输出目录>/limage.r5.windows.test.exe ./cmd/limage
go build -trimpath -ldflags='-s -w -H=windowsgui' -o <输出目录>/SeisForgeStudio_compare_attribute_desktop_fix_r5_x64.exe ./cmd/limage
```

r5 候选：Windows x64，PE machine `0x8664`，Subsystem `2`，11,408,384 字节，SHA-256 `9BC6807DDC2960B7A2D5925AFEA5558847F528A2FCD2FD79B6EFFBEC0F671257`。最终全量测试 26 个测试包通过，3 个无测试包；顶层测试 926 通过、26 跳过、0 失败。针对性测试、`gofmt`、差异检查与 Windows 测试／GUI 构建通过；全量日志见 `go-test-r5-windows.jsonl`。数值回读、真实桌面、原生隐藏窗口和编译结果分别记录，不互相代替。

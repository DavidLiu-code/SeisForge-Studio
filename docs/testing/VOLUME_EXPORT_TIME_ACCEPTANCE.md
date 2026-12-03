# 三维数值导出的绝对时间回归

三维“出 → 导出三维 SEG-Y 范围”的时间输入是**绝对毫秒**。默认以当前对象的显示参考道时间轴换算可见样点窗；手填端点只选取落在真实采样网格内的样点，端点在网格上时包含端点。默认文件名和结果摘要使用实际写出的范围，而不使用未对齐的请求端点。

导出依真实 Inline / Crossline 排序。同一对 A/B 物理道分别读取起时、采样间隔、有效样点数后，取时间交集并以各自下标读取。差值为 A−B；不存在的道和没有共同时间的道不会补零，并在结果摘要中计数。配对位置有重复道、采样间隔不同、不是整数样点偏移或起时无法以当前写出器精确表示时，报告原因而不重采样。固定长度 SEG-Y 不混写不同样点数；此时需缩小到共同时间窗。已声明的非单位时间比例因子目前明确拒绝，而不视作 1。

三维 Inline / Crossline / Time Slice 的差值使用同一数值取样逻辑。屏幕上没有共同覆盖的区域是无效位置，不等同于真实的零残差。成功写出前，数值写出器独立回读临时文件，再原子发布。

## 可复跑检查

```powershell
go test ./cmd/limage ./internal/segy -count=1 -run '^(TestVolumeRangeExport|TestVolumeResidualRenderMatchesExportClockAndGeometry|TestVolumeViewSamplesShareExportPhysicalClock|TestAlignExportTimeWindow|TestExportTraceSampleClock|TestCompareNumericalExportDefaultFilteredPreservesSourceHeaders)' -v
go test ./... -count=1
git diff --check
```

Windows 测试现场生成两份规则三维 SEG-Y（2 × 3 道，32 样点/道，dt = 2 ms）。A 起时 800 ms、B 起时 804 ms，B 的记录顺序反转；事件在绝对 820 ms。测试从标准二进制卷头、扩展卷头计数、每道道头和 IEEE 样值直接解码输出，不使用被测 Reader 解码结果。

| 请求 808–832 ms | 预期 | 修复前实际 | 修复后独立回读 |
| --- | --- | --- | --- |
| A / B / 差样点数 | 每道 13 | 每道 1；两侧旧下标都被夹至 31 | 每道 13 |
| A / B / 差 Delay | 每道 808 ms | 862 / 866 / 862 ms | 每道 808 ms |
| 相同事件 | 同一位置、零基下标 6，差值全零 | 反射已不在输出内，差的零值没有证明对齐 | A、B 在下标 6 相同，最大绝对残差 0 |
| 控制道事件 A=1、B=0.75 | 只有该道在下标 6 为 +0.25 | 未单独执行控制组 | 只有该点 +0.25；最大绝对残差 0.25 |
| Inline 1870 横向对照 | 二维/三维逐道一致 | 旧三维只写 1 样点，不能逐样点对照 | A、B、差各 3 道；IL/XL、CDP、逐道 Delay、dt 和全部 13 样值一致 |

桌面流程与这些数值断言分开验收：打开合成 A，进入“体”并加载 B，从同一对话框分别导出 A、B、差，时间设为 808–832 ms；再重新打开写出的文件，并核对时间、几何及 820 ms 反射。仅通过测试或构建不能记为完成桌面验收。

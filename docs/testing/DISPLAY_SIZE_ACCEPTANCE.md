# 叠后显示大小验收

测试对象为 Windows x64 的普通叠后时间剖面和「比」工作区。公开开发线的 C 是 A−B；此版本没有层位菜单或反拉平 C 入口，不以 A−B 替代该入口验收。

改动位置：

- 设置页、焦点与参数入口：`display_editor_windows.go`、`display_editor_ui_windows.go`、`display_editor_gradient_windows.go`、`profile_viewport_windows.go`、`profile_bookmarks_windows.go`、`main_windows.go`。
- 共享固定画布、滚动、Compare 与图像输出：`profile_canvas_windows.go`、`profile_scrollbars_windows.go`、`compare_windows.go`、`compare_profile_modes_windows.go`、`display_seismic_windows.go`、`display_surface_windows.go`。
- 原样值缓存和可见窗口捕获：`poststack_view_filter_windows.go`、`compare_export_selection_windows.go`。不修改数值序列或 SEG-Y 格式。
- 单位换算和回归：`internal/display/section_canvas.go` 及其测试，`profile_size_editor_windows_test.go`、`profile_canvas_windows_test.go`、`profile_scrollbars_windows_test.go`、`internal/testsegy/display_size_test.go`。未列路径的 Go 文件均在 `cmd/limage`。

## 确定性夹具与自动测试

原包名 `DisplaySize_101tr_2ms.sgy` 未在可访问位置找到，以下使用生成夹具，不冒充原件。夹具为 Inline 1870、XL 400–500、101 道 × 2001 样点，dt=2 ms，绝对时窗 0–4000 ms，IEEE float32。逐道以原始字节独立读取道头和 1200 ms 标志值：XL 446 对应物理第 47 道，标志值为 1546；切换至 Crossline 446 仅有一道。原始夹具与供 B 使用的副本 SHA-256 相同：`19959e74b70b7b89fd6585fb49407d7ca9087cf25eca24317a70661c344f63a8`。应用继续禁止把同一个路径同时使用为 A、B。

```powershell
go test ./internal/testsegy -run TestDisplaySizePortableFixture -count=1 -v
go test ./internal/display -run TestSectionCanvas -count=1
go test ./cmd/limage -run 'TestProfileFixed|TestProfileSizeEditor|Test.*Export' -count=1
go test ./... -count=1
```

若需保存测试夹具，在一个已有的空测试输出目录中设置 `SEISFORGE_DISPLAY_SIZE_FIXTURE_DIR` 后重跑第一个命令；它不覆盖已有同名文件。

800×400 设备像素是滚动条预留前的绘图分配尺寸；下表统计首尾像素实际覆盖的道/样点单元。算法以 `DPI/2.54/道密度` 和 `DPI/2.54×时间比例×dt(s)` 得到像素间距，不按图框重新拟合。

| 测试 DPI | 3 道/cm、16 cm/s | 6 道/cm、8 cm/s |
| --- | ---: | ---: |
| 96 | 63 道 × 317 点 | 101 道 × 661 点 |
| 120 | 50 道 × 251 点 | 99 道 × 501 点 |
| 144 | 41 道 × 206 点 | 82 道 × 412 点 |

96 DPI 下测试夹具的 101 道是上限，6 道/cm 时自然宽度 637 px，剩余宽度留白；另以 301 道逻辑画布解除总道数限制，实测 63→125 道。16→8 cm/s 时每秒高度由约 604.72 px 降为 302.36 px。关闭或增加某方向滚动条会改变另一方向的净可用空间，所以同一窗口不保证可见样点恰好翻倍。

Windows 测试还覆盖：隐藏原生 HWND 中的三页显隐及标签、滑块/数值双向更新、96/120/144 DPI 布局、单道最小显示宽度、原生滚动命令和超过 16 位的滑块位置、首末真坐标命中、链接/独立滚动和帧缓存复用。它们不是桌面交互截图。

## Windows 桌面记录

1. 旧版在仅含一个横向位置的剖面上复现「显示大小」残留直方图和范围标签；旧适应窗口把单道拉满画面。基线截图：`baseline-settings-overlap.png`。未修改源文件。
2. 首个修复候选中，合成剖面的「显示大小」页不再叠绘。以 3 道/cm、16 cm/s、振幅 100% 应用，弹窗仍打开；截图 `settings-fixed.png`。关闭后原剖面仍可操作，纵向滑块实际拖到 4000 ms；截图 `main-fixed-end.png`。主图两条相隔 200 ms 的时间刻度相距约 151 px，对应此次桌面渲染有效 DPI 约 120（125%）；未切换系统设置。
3. 进入「比」后 A 保留 3002 ms 的视窗起点，加载字节相同的 B 副本。由 B 滚动后，A/B 两列都显示 346–1318 ms；打开 A−B 后三列时间一致，A/B 同相，差图为零色。截图 `compare-linked-triple-qa.png`。这一截图也记录了验收中发现的长刻度及横轴标题裁切，不能当作最终修复通过的证据。
4. 最终候选重新执行「色标→坐标→显示大小→重复应用→色标→显示大小→关闭」，无旧页覆盖，关闭后无障碍焦点回到所属剖面。截图 `settings-final.png`、`main-fixed-final.png`。
5. 复测最终双联和三联：同一条件下主图 XL 400–500，双联 XL 400–451，三联 XL 400–430，面板变窄而道间距未缩放。由 B 拖动纵向滚动条后三图都为 682–1640 ms；点 C 中 XL 407、1202.0 ms，状态栏实际读到 `A−B 振幅 0`。先前被遮挡的时间标签和最底部的 Crossline 标题均完整可见。截图 `compare-dual-final.png`、`compare-linked-triple-final.png`。
6. 最终候选在合成主图命中 XL 446 后改为 Crossline，实际只有 Inline 1870 一道，绘制成约 16 px 宽的独立道，只显示右侧时间滚动条；可拖至 4000 ms，截图 `single-xl446-final.png`。重开设置保留已应用比例；实际拖动两根参数滑块，数值框更新为 6.026 道/cm、7.988 cm/s，振幅仍为 100%。应用后同高的单道末端视窗由 3002–4000 ms 变为 1998–4000 ms，截图 `settings-near-six-eight-final.png`、`single-xl446-near-eight-final.png`。
7. 96 DPI、800×400 的计数以及解除联动后的独立滚动以上述自动测试作为证据；它们不等同于该组合的桌面结果。系统缩放没有改写。

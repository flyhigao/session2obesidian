### 项目需求：多设备 Pi Agent Session 自动清洗、归档与 Obsidian 知识库同步方案

#### 1. 背景与环境
- **使用场景**：我在 **5 台不同设备**（包含 Mac 和 Windows）上使用 **Pi Agent** 进行 Vibe Coding。
- **终端阅读环境**：在 **Mac、Windows 和手机** 上安装 **Obsidian**，通过连接一个 **GitHub 私有仓库** 实现多端统一同步、查阅和知识关联。
- **数据体量**：每天平均新增清洗后的纯文本约 **1 MB**（按年累计约 365 MB）。

#### 2. 核心功能需求
1. **自动提取与数据清洗**
   - 读取 Pi Agent 本地生成的 session 文件（如 `~/.pi/agent/sessions` 下的 `.jsonl`）。
   - **严格过滤**：仅保留**我的输入（user）**和**模型的文本输出（assistant）**，完全剔除 `thinking` 推理过程以及中间的 `tool_calls` / `tool_results` 调用记录。
   - 正确处理输出中的 Markdown 代码块围栏，避免破坏文档排版。
   - 在导出/推送前具备基础的敏感信息提醒或处理考量（如 API Key、Token 等）。

2. **面向 Obsidian 关联的 Markdown 格式化**
   - 不要把一天的内容塞进单个超大文件，需拆分为独立、轻量的 Markdown 文件。
   - 文件顶部自动生成 **YAML Frontmatter**，包含：`date`（日期）、`device`（设备主机名）、`project`（以 `[[项目名]]` 双链形式呈现）、`tech_stack`（可自动识别或预留 `[[技术栈]]` 双链标签）、`status`（默认 `raw`）。
   - 方便我在 Obsidian 中利用双向链接、反向链接面板、局部关系图谱以及 Dataview 插件把散落在 5 台机器上的历史对话关联起来。

3. **5 台设备无冲突自动同步至 GitHub**
   - 尽量以 **Pi Agent 扩展（Extension，放在 `~/.pi/agent/extensions/`）** 或轻量级后台脚本的形式实现，在 **session 结束/退出时自动触发**（静默运行，不打断正常写代码）。
   - 目录结构需按 **`年 / 月 / 设备主机名(hostname)`** 隔离存放（例如 `01-Raw-Sessions/2026/12/mac-studio/2026-12-25-项目名.md`），避免 5 台设备并发推送时产生 Git 文件冲突。
   - 自动执行 `git pull --rebase && git add . && git commit && git push`（需妥善处理离线失败或重试，不要阻塞终端退出）。

#### 3. 希望你交付的内容
1. 可直接部署到 Mac 和 Windows 5 台设备上的 **Pi Agent 自动清洗与 Git 推送扩展代码**（及依赖/配置说明）。
2. 一套配套的 **Obsidian 仓库目录分层方案**（区分自动写入的原始日志层 `01-Raw-Sessions/`、项目索引层 `02-Projects/`、常青总结层 `03-Patterns/`）。
3. 一份可用于项目主页的 **Dataview 自动汇总模板**，能自动拉取某项目下跨设备的历史 session 列表。
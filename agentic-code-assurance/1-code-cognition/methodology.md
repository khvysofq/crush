# 代码认知方法论

> **适用范围**：代码认知阶段的四个引擎阶段（metadata → module_iteration → deep_analysis → assembly）。
> 本文档将原 7 个 Phase 文档和 7 个 Skill 文档的核心方法论整合为 4 个章节，
> 每个章节对应一个引擎阶段。定义文件和模板文件保持独立引用。

---

## Section 1: 元数据采集

> 对应引擎阶段 `metadata`。纯机械化采集，禁止任何主观分析。

### 输入

- C/C++ 工程源码树
- 构建配置文件（CMakeLists.txt / BUILD / Makefile 等）

### 输出

| 产出物 | 路径 | 必须 |
|---|---|---|
| 工程元数据报告 | `docs/codearch/engineering_metadata.md` | ✅ |

### 任务清单

#### 任务 1: 目录结构扫描

```bash
find . -maxdepth 3 -type d | grep -v '\./\.' | sort
```

将输出完整粘贴到报告的「目录结构（前三层）」章节。

#### 任务 2: 构建 Target 提取

```bash
# CMake 项目
grep -r "add_library\|add_executable\|add_test" . --include="CMakeLists.txt" | head -40

# Bazel 项目
grep -r "cc_library\|cc_binary\|cc_test" . --include="BUILD*" | head -40
```

将结果整理到报告的「构建 Target 列表」表格。

#### 任务 3: 代码行数统计

```bash
for dir in src/*/; do
  echo "=== $dir ==="
  find "$dir" -name "*.cpp" -o -name "*.h" -o -name "*.c" | xargs wc -l 2>/dev/null | tail -1
done
```

若系统安装了 `cloc`，可使用更精确的统计：

```bash
cloc --by-file-by-lang --csv src/
```

将结果填入报告的「各目录代码行数统计」表格。

#### 任务 4: 命名空间提取

```bash
grep -rn "^namespace " . --include="*.h" --include="*.cpp" | sed 's/.*namespace //' | sed 's/{.*//' | sort -u
```

#### 任务 5: 文档清单

```bash
find . -name "README*" -o -name "*.md" -o -name "AGENTS.md" -o -name "CONTRIBUTING*" | head -20
```

#### 任务 6: 测试目录识别

```bash
# 测试目录
find . -type d -name "test*" -o -type d -name "*test" -o -type d -name "*unittest*" 2>/dev/null

# 测试框架检测
grep -rn "gtest\|TEST(\|TEST_F(\|Catch\|BOOST_AUTO_TEST" . --include="*.cpp" --include="*.c" | head -10
```

#### 任务 7: 自适应复杂度阈值计算

基于任务 3 采集的代码行数，计算项目自适应的复杂度阈值。这些阈值将被 P2 评级和 P3 收敛检查引用。

```bash
T=$(find src/ -name "*.cpp" -o -name "*.h" -o -name "*.c" 2>/dev/null | xargs wc -l 2>/dev/null | tail -1 | awk '{print $1}')
echo "工程总有效代码行数 T = $T"

FLOOR_HIGH=$(( T * 15 / 100 ))
[ $FLOOR_HIGH -lt 3000 ] && FLOOR_HIGH=3000

SPLIT_EVAL=$(( T * 8 / 100 ))
[ $SPLIT_EVAL -lt 1500 ] && SPLIT_EVAL=1500

PER_DIR_JUSTIFY=$(( T * 25 / 100 ))
[ $PER_DIR_JUSTIFY -lt 8000 ] && PER_DIR_JUSTIFY=8000

echo "地板阈值_高 = $FLOOR_HIGH (max(T*15%, 3000))"
echo "拆分评估阈值 = $SPLIT_EVAL (max(T*8%, 1500))"
echo "逐目录论证阈值 = $PER_DIR_JUSTIFY (max(T*25%, 8000))"
```

详见 [objective_metrics — 阈值配置](definitions/objective_metrics.md)。

#### 任务 8: 汇总到报告

使用模板 [engineering_metadata.md](templates/engineering_metadata.md) 格式化所有采集数据。

### 验收标准

- `docs/codearch/engineering_metadata.md` 文件已生成。
- 报告包含全部 7 个章节（目录结构、构建 Target、代码行数、命名空间、文档清单、测试目录、复杂度阈值配置）。
- 复杂度阈值配置已基于工程总代码量计算填写。
- 所有数据均来自命令直接输出，无模型解读或主观分析。

### 关键约束

| DO | DON'T |
|---|---|
| 执行所有列出的命令，完整记录输出 | 不要对采集结果做任何解读或分析——那是模块迭代阶段的职责 |

---

## Section 2: 模块迭代协议

> 对应引擎阶段 `module_iteration`。包含 P1（模块识别）→ P2（复杂度评级）→ P3（收敛评估）的迭代循环，最多 3 轮。

### 输入

| 输入 | 来源 |
|---|---|
| `docs/codearch/engineering_metadata.md` | 元数据阶段产出 |
| 目标范围 | 首次：整个项目；迭代重入：P3 指定的模块 |

### 输出

| 产出物 | 路径 | 必须 |
|---|---|---|
| 各模块 L1 报告 | `docs/codearch/modules/<module_name>.md` | ✅ |
| 模块索引 | `docs/codearch/overall_report.md` 中 | ✅ |
| 依赖关系图 | `docs/codearch/overall_report.md` 中（Mermaid） | ✅ |

### P1: 模块识别与 L1 报告生成

#### 任务 1: 结构化候选识别（客观）

基于 engineering_metadata 数据：

1. 列出所有构建目标（build target）作为候选模块。
2. 将目录结构映射为候选模块（一个顶层目录 = 一个候选）。
3. 与命名空间列表交叉验证。
4. 记录每个候选的：名称、路径、近似代码行数。

```bash
grep -r "add_library\|add_executable" . --include="CMakeLists.txt" | \
  sed 's/.*add_library(\|.*add_executable(//' | sed 's/ .*//' | sort -u
```

#### 任务 2: 语义验证（主观）

对每个候选模块评估：

- 该边界是否对应一个语义上独立的职责？
- 边界内代码的内聚度如何（高 / 中 / 低）？
- 是否有候选应当合并（两个构建目标实际属于同一逻辑模块）？
- 是否有候选应当拆分（一个构建目标包含明显不同的职责）？

对每个合并/拆分决策，记录具体理由。

#### 任务 3: 候选方案对比（可选）

若任务 2 中产生了调整：

1. 输出原始结构化分解（任务 1 结果）。
2. 输出调整后分解。
3. 对比差异，记录每项调整的原因。

#### 任务 4: 生成 L1 报告 [可并行]

对每个最终确认的模块：

1. 在 `docs/codearch/modules/` 下创建 `<module_name>.md`，使用 [L1 模板](templates/module-report-L1.md)。
2. 填写：模块名称、路径、代码指标、一句话职责描述、依赖概览。
3. **留空**复杂度评级（由 P2 填写）。
4. **留空**拆分说明（由 P2 填写）。

```bash
MODULE_PATH="src/<module>"
grep -r "#include" $MODULE_PATH --include="*.cpp" --include="*.h" | \
  grep -v "third_party" | sed 's/.*#include [<"]\(.*\)[>"]/\1/' | sort -u
```

#### 任务 5: 更新模块索引

更新 `docs/codearch/overall_report.md` 中的模块索引：

- 新识别的模块添加到模块表格。
- 迭代重入时：在父模块下以 ↳ 缩进添加子模块，父模块标记为「已拆分」。

#### 任务 6: 拆分状态确认（仅迭代重入时）

**P1 是唯一有权将模块拆分状态从「待拆」更新为「已拆」的阶段**。

```bash
PARENT_MODULE="<parent_module_name>"
SUB_MODULES="<sub1> <sub2> <sub3>"
ALL_OK=1
for sub in $SUB_MODULES; do
  if [ -f "docs/codearch/modules/${sub}.md" ] || [ -f "docs/codearch/modules/${PARENT_MODULE}-${sub}.md" ]; then
    echo "OK: $sub"
  else
    echo "FAIL: $sub — report file not found"
    ALL_OK=0
  fi
done
[ $ALL_OK -eq 1 ] && echo "All sub-module reports verified" || echo "ERROR: Some reports missing, cannot mark as 已拆"
```

仅当所有子模块报告文件验证通过后，才将父模块状态更新为「已拆」。

### P2: 证据驱动复杂度评级

参考文档：[complexity_levels](definitions/complexity_levels.md)、[objective_metrics](definitions/objective_metrics.md)。

#### 任务 1: 客观证据采集 [可并行，每模块独立]

对每个模块采集模块级客观指标：

```bash
MODULE_PATH="src/<module>"

# 代码行数
find $MODULE_PATH -name "*.cpp" -o -name "*.h" -o -name "*.c" | xargs wc -l | tail -1

# 类/结构体数量
grep -rn "^class \|^struct " $MODULE_PATH --include="*.h" | wc -l

# 公开头文件数量
ls $MODULE_PATH/*.h 2>/dev/null | wc -l

# 线程/并发
grep -rn "pthread\|std::thread\|mutex\|atomic" $MODULE_PATH --include="*.cpp" --include="*.h" | head -3

# I/O
grep -rn "fopen\|ifstream\|socket\|connect" $MODULE_PATH --include="*.cpp" --include="*.c" | head -3

# 硬件/SDK
grep -rn "ioctl\|cuda\|opencl\|tensorrt" $MODULE_PATH --include="*.cpp" --include="*.h" | head -3

# 锁/互斥量数量
grep -rn "std::mutex\|pthread_mutex\|std::atomic\|std::lock_guard\|std::unique_lock" $MODULE_PATH --include="*.h" --include="*.cpp" | wc -l
```

**密度信号计算**：

- **并发密度** = 锁/互斥量数量 ÷ (模块代码行数 / 1000)，> 3 个/千行为高信号。
- **接口密度** = 类/结构体数量 ÷ (模块代码行数 / 1000)，> 5 个/千行为高信号。
- **外部依赖广度** = 命中的外部依赖类型种类数（I/O、网络、线程/并发、硬件/SDK、全局状态），≥ 3 种为高信号。
- **模块体量占比** = 模块代码行数 ÷ T，> 30% 为高信号。

#### 任务 2: 结构化主观推理 [可并行，每模块独立]

对每个模块执行 6 个维度的结构化推理（每个维度须引用证据并给出结论）：

| 维度 | 方法 | 等级映射 |
|---|---|---|
| a) 代码规模 | 引用行数、类数量，评估代码密度 | 低/中/高/极高 |
| b) 依赖交互 | 引用依赖数、外部依赖类型，评估交互模式 | 低/中/高/极高 |
| c) 并发 | 引用 mutex 数量、线程使用，评估锁协调 | 低/中/高/极高 |
| d) 认知 | 列出核心概念数量 | ≤3→低, 4-6→中, 7-10→高, >10→极高 |
| e) 可拆分性 | 独立职责/数据流/并发区域 | 可拆/不可拆/需评估 |
| f) 复杂度密度 | 4 个密度信号的触发数 | 0→低, 1→中, 2→高, ≥3→极高 |

#### 任务 3: 客观指标地板检查

从 engineering_metadata.md 读取阈值参数执行地板检查：

| 触发条件 | 要求 |
|---|---|
| 代码 > **地板阈值_高** 且评级 < 高 | 必须给出充分理由，否则提升至「高」 |
| 维度 f 密度信号 ≥ 3 且评级 < 高 | 密度地板：必须提升至「高」 |
| 硬件/SDK 依赖且评级 < 极高 | 必须给出充分理由，否则提升至「极高」 |
| 代码 > **拆分评估阈值** 或类 > 10 | 必须填写拆分评估 |

#### 任务 4: 最终评级与拆分说明

1. 综合维度 a–f + 地板检查 → 最终评级。
2. 撰写一段话的评级理由。
3. 对**极高**模块：必须填写拆分说明（待拆 / 不拆）。
4. 对**高**模块且满足触发条件：必须填写拆分说明。
5. **P2 禁写「已拆」**——P2 不创建子模块报告文件，无权声称拆分已完成。

#### 任务 5: 依赖关系整体分析 [串行]

所有模块评级完成后：

1. 分析跨模块 `#include` 和链接依赖。
2. 识别依赖类型（调用 / 数据传递 / 事件通知 / 配置读取 / 继承）。
3. 识别 HUB 模块（被 ≥ 3 个其他模块依赖）。
4. 在总体报告中生成 Mermaid 依赖关系图。

#### 反偷懒提示

> 评级将在 P3 收敛评估中被自动化脚本交叉验证。P3 会程序化检查每个模块的代码行数与评级是否符合地板规则。阈值从 `engineering_metadata.md` 动态读取。若脚本检测到违规，将判定未收敛并要求返回 P2 重新评级——无法通过主观推理绕过地板规则。

### P3: 收敛评估

#### 任务 0: 自动化验证门禁（硬门禁，必须首先执行）

**Check A — 地板规则合规性**：

```bash
echo "=== 地板规则合规性检查 ==="
FLOOR_VIOLATIONS=0
META="docs/codearch/engineering_metadata.md"
FLOOR_HIGH=$(grep -oP '地板阈值_高\s*\|\s*\K[0-9]+' "$META" 2>/dev/null | head -1)
if [ -z "$FLOOR_HIGH" ]; then
  echo "WARNING: 无法读取地板阈值_高，使用默认值 3000"
  FLOOR_HIGH=3000
fi

for f in docs/codearch/modules/*.md; do
  module=$(basename "$f" .md)
  lines=$(grep -oP '代码行数\s*\|\s*\K[0-9,]+' "$f" 2>/dev/null | tr -d ',' | head -1)
  rating=$(grep -oP '\*{0,2}等级\*{0,2}\s*[:：]\s*\K(低|中|高|极高)' "$f" 2>/dev/null | head -1)
  density_signals=$(grep -oP '密度高信号数\s*\|\s*\K[0-9]+' "$f" 2>/dev/null | head -1)

  if [ -n "$lines" ] && [ "$lines" -gt "$FLOOR_HIGH" ]; then
    if [ "$rating" = "低" ] || [ "$rating" = "中" ]; then
      echo "VIOLATION: $module ($lines lines > $FLOOR_HIGH, rated '$rating')"
      FLOOR_VIOLATIONS=$((FLOOR_VIOLATIONS + 1))
    fi
  fi

  if [ -n "$density_signals" ] && [ "$density_signals" -ge 3 ]; then
    if [ "$rating" = "低" ] || [ "$rating" = "中" ]; then
      echo "VIOLATION: $module (密度高信号=$density_signals >= 3, rated '$rating')"
      FLOOR_VIOLATIONS=$((FLOOR_VIOLATIONS + 1))
    fi
  fi
done
echo "地板规则违规数: $FLOOR_VIOLATIONS"
```

**Check B — 已拆报告存在性**：

```bash
echo "=== 已拆报告存在性检查 ==="
MISSING_REPORTS=0
for f in docs/codearch/modules/*.md; do
  module=$(basename "$f" .md)
  if grep -q '结论.*已拆' "$f" 2>/dev/null; then
    subs=$(grep '已拆' "$f" | grep -oP '子模块[：:]\s*\K[^)]+' | tr '、,/' '\n')
    while IFS= read -r sub; do
      sub=$(echo "$sub" | xargs)
      [ -z "$sub" ] && continue
      found=0
      [ -f "docs/codearch/modules/${sub}.md" ] && found=1
      [ -f "docs/codearch/modules/${module}-${sub}.md" ] && found=1
      [ $found -eq 0 ] && echo "MISSING: $module → '$sub'" && MISSING_REPORTS=$((MISSING_REPORTS + 1))
    done <<< "$subs"
  fi
done
echo "缺失子模块报告数: $MISSING_REPORTS"
```

**门禁判定**：FLOOR_VIOLATIONS > 0 或 MISSING_REPORTS > 0 → 直接判定未收敛。

#### 任务 1: 叶子模块收敛检查

| 情况 | 判定 |
|---|---|
| 复杂度 ≤ 中，且代码行数 ≤ 地板阈值_高 且密度高信号 < 3 | ✅ 已收敛 |
| 复杂度 高/极高，拆分状态为「已拆」且子模块报告已验证存在 | ✅ 已收敛 |
| 复杂度 高/极高，拆分状态为「不拆」且理由合格 | ✅ 已收敛 |
| 复杂度 高/极高，拆分状态为「待拆」或无拆分说明 | ❌ 未收敛 |

#### 任务 2: 评级交叉验证

在门禁脚本基础上，逐个检查所有评级为低/中的模块，重点关注：

- 代码行数 > 拆分评估阈值但评级为中。
- 密度高信号 ≥ 2 但评级为低/中。
- 存在线程/并发机制但评级为低/中。
- 存在硬件/SDK 依赖但评级 < 极高。

#### 任务 3: 粒度一致性检查

- 同层级模块之间，若某模块体量是其兄弟模块的 5 倍以上 → 标记可能需进一步分解。
- 若某模块非常小（< 200 行）→ 标记可能需与兄弟模块合并。

#### 任务 4: 索引一致性检查

```bash
grep -oE 'modules/[^)]+\.md' docs/codearch/overall_report.md | sort -u | while read p; do
  [ -f "docs/codearch/$p" ] && echo "OK $p" || echo "MISSING $p"
done

for f in docs/codearch/modules/*.md; do
  p="modules/$(basename $f)"
  grep -q "$p" docs/codearch/overall_report.md && echo "INDEXED $p" || echo "UNINDEXED $p"
done
```

#### 任务 5: 收敛结论

- 任务 0 未通过 → 「未收敛（门禁未通过）」+ 再入列表。
- 任务 0 通过 + 任务 1–4 全通过 → 「已收敛」。
- 任务 0 通过 + 任一不通过 → 再入列表。
- 迭代轮数达 3 轮 → 强制收敛，标注「已达迭代上限」。

参考：[convergence_criteria](definitions/convergence_criteria.md)。

### 验收标准（模块迭代阶段）

- 所有 L1 报告已生成并包含 6 维度结构化评级。
- 所有高/极高模块均包含拆分说明。
- 模块依赖关系图已更新到总体报告。
- 收敛评估已执行且结论为「已收敛」或「已达迭代上限」。

---

## Section 3: 深度分析与编译门禁

> 对应引擎阶段 `deep_analysis`。包含 P4（L1→L2 深度分析）和 P5（编译与测试环境验证）。

### 输入

- 所有模块的 L1 报告（已通过收敛评估）。
- 工程源代码。
- `docs/codearch/engineering_metadata.md`。

### 输出

| 产出物 | 路径 | 必须 |
|---|---|---|
| L2 报告（所有模块） | `docs/codearch/modules/<module_name>.md` | ✅ |
| 构建与测试文档 | `docs/codearch/build_and_tests.md` | ✅ |

### P4: 深度分析（L1 → L2 升级）

参考模板：[module-report-L2](templates/module-report-L2.md)、[产出结构约定](definitions/output_structure.md)。

执行顺序：任务 0 必须首先通过；任务 1–6、8–9 可按模块并行；任务 7 串行；任务 10 最后。

#### 任务 0: 拆分状态与评级完整性预检（安全网）

运行与 P3 Task 0 相同的自动化检查。若输出包含任何 `BLOCK` 行，须返回模块迭代阶段。

#### 任务 1: 关键设计要点 [每模块，可并行]

识别 3–5 个关键设计要点：主要入口函数/类、核心数据结构、线程/并发假设、错误处理策略、扩展点。

#### 任务 2: 代码特征扫描 [每模块，可并行]

按 [output_structure](definitions/output_structure.md) 扫描并记录：

- **内存管理**: RAII / 智能指针 / 手动管理 / 混合。
- **并发模型**: 是否多线程、同步机制。
- **I/O 操作**: 文件 I/O、网络 I/O。
- **外部数据处理**: 是否处理外部输入、数据来源。
- **错误处理**: 返回错误码 / 异常 / 混合。

```bash
MODULE_PATH="src/<module>"
grep -rn "malloc\|calloc\|new \|delete \|unique_ptr\|shared_ptr" $MODULE_PATH --include="*.cpp" | head -5
grep -rn "pthread\|std::thread\|mutex\|atomic" $MODULE_PATH --include="*.cpp" --include="*.h" | head -5
grep -rn "fopen\|ifstream\|socket\|connect" $MODULE_PATH --include="*.cpp" --include="*.c" | head -5
grep -rn "throw\|catch\|errno\|perror" $MODULE_PATH --include="*.cpp" | head -5
```

#### 任务 3: 关键代码位置索引 [每模块，可并行]

- **主要入口点**：函数/类、file:line、简要说明。
- **外部数据入口**（若有）：含首道校验位置。
- **错误/异常路径**（关键）：触发条件、清理逻辑位置、是否完整。

#### 任务 4: 关键数据流路径分析 [每模块，可并行]

- 识别关键数据入口点。
- 追踪数据从入口到出口的流转路径。
- 标记所有权转移点（`std::move`、裸指针交接等）。
- 填写数据流表格：路径名、起点、经过、终点、所有权转移。

#### 任务 5: 生命周期与所有权模型 [每模块，可并行]

仅针对涉及手动内存管理或跨函数/跨模块生命周期的模块：

- 追踪关键对象/资源：创建位置、销毁位置、所有权模型、转移点。
- 无动态分配的模块：标注「无需记录」。

#### 任务 6: 并发不变量提取 [每多线程模块，可并行]

仅针对多线程模块：

- 受保护数据/结构。
- 保护机制（mutex / atomic / 读写锁等）。
- 锁获取顺序约定。
- 线程上下文假设。

单线程模块：填写「本模块为单线程模型，无并发不变量」。

#### 任务 7: 模块关系结构化 [串行]

为**所有**模块填写「与其它模块的关系」结构化表格：

- **上游依赖**：模块名、依赖类型、是否涉及跨模块所有权转移。
- **下游依赖**：同上。
- 识别枢纽模块（被 ≥3 个模块依赖）。
- 更新总体报告的模块依赖图。

#### 任务 8: 信息来源与使用示例 [每模块，可并行]

- 记录信息来源（README、测试文件、头文件注释、代码分析等）。
- 提供至少一个使用示例（从测试/示例代码提取或 Agent 编写，须标注来源）。
- 高/极高模块：填写「验证状态」章节。

#### 任务 9: 父模块子模块索引 [仅已拆分模块]

- 列出子模块：名称、路径/范围、复杂度、报告链接。
- 注明拆分依据。

#### 任务 10: 升级标记

- 将报告头部从 `报告层级: L1` 修改为 `报告层级: L2（完整版）`。
- 验证所有 L2 必填章节均已填写。
- 更新总体报告的「技术特征统计」表格。

### P5: 编译与测试环境验证（硬性门禁）

#### 任务 1: 梳理编译系统

识别构建系统类型与主入口，文档化常用命令。

```bash
ls -la CMakeLists.txt Makefile BUILD WORKSPACE 2>/dev/null
grep -r "add_executable\|add_library\|add_test" . --include="CMakeLists.txt" | head -40
```

#### 任务 2: 判断单元测试体系

确认是否存在单元测试及所用框架。

```bash
find . -type d -name "test*" -o -type d -name "*test" 2>/dev/null
grep -rn "gtest\|TEST(\|Catch\|CHECK\|assert" . --include="*.cpp" --include="*.c" | head -20
```

#### 任务 3: 文档化测试运行方式

写出如何运行全部测试、如何按 target/过滤运行，提供可直接复制执行的命令。

#### 任务 4: 编译与测试环境验证（硬性门禁）

1. **执行构建命令**：记录 exit code 与关键输出。
2. **执行测试套件**：记录通过/失败数量。
3. **记录环境验证状态**至 `docs/codearch/build_and_tests.md`。

**门禁判定**：

- 构建失败 → **中止工作流**。
- 测试不可运行 → **中止工作流**。
- 构建成功且测试可运行 → 继续。

### 验收标准（深度分析阶段）

- 所有模块报告均为 L2 层级。
- 每份 L2 报告包含全部必填章节。
- `docs/codearch/build_and_tests.md` 存在且含「环境验证状态」。
- 构建与测试均通过。

---

## Section 4: 报告汇总

> 对应引擎阶段 `assembly`。汇总总体报告，验证完整性。

### 输入

- P0–P5 各阶段的产出。
- [产出路径与报告结构约定](definitions/output_structure.md)。

### 输出

| 产出物 | 路径 | 必须 |
|---|---|---|
| 总体报告（最终版） | `docs/codearch/overall_report.md` | ✅ |

### 任务清单

#### 任务 1: 汇总总体报告

确保 `docs/codearch/overall_report.md` 包含全部必填章节，参照 [总体报告模板](templates/overall-report.md)：

1. **工程概览**：工程目标、输入、输出、主流程。
2. **技术特征概览**：语言与标准、技术特征统计、入口点索引。
3. **模块索引**：模块列表（含增强结构）、模块依赖图（Mermaid）、跨模块关系摘要。
4. **构建与测试摘要**：简要说明或链接到 `build_and_tests.md`。
5. **信息来源汇总**：分析过程中发现并利用的文档与信息源。

#### 任务 2: 模块索引完整性

- 模块列表含状态列（叶子 / 已拆分）。
- 已拆分模块的子模块以 `↳` 缩进展示。
- 依赖图为 Mermaid 格式，含依赖类型标注。
- 枢纽模块标注 `[HUB]`。
- 跨模块关系摘要为 2–3 段描述性文字。

#### 任务 3: 引用校验

```bash
grep -oE 'modules/[^)]+\.md' docs/codearch/overall_report.md | sort -u | while read p; do
  [ -f "docs/codearch/$p" ] && echo "OK $p" || echo "BROKEN $p"
done
```

断裂链接必须修正。

#### 任务 4: L2 报告完整性抽查

随机或按优先级抽查 2–5 份模块报告，确认包含 L2 必填章节：职责描述、边界、依赖、复杂度评级、关键设计要点、代码特征、关键代码位置索引、关键数据流路径、与其它模块的关系。缺项则退回深度分析阶段补充。

#### 任务 5: 技术特征统计

核对总体报告的「技术特征统计」表格与各模块报告的代码特征一致且为最新。

### 验收标准（报告汇总阶段）

- `docs/codearch/overall_report.md` 存在且包含全部必填章节。
- 所有模块链接指向存在的文件（无断裂链接）。
- 模块索引含状态列与层次缩进。
- 依赖图（Mermaid）存在且含依赖类型标注。
- 技术特征统计为最新状态。

### 关键约束

| DO | DON'T |
|---|---|
| 以 [output_structure](definitions/output_structure.md) 为标准 | 不在总体报告中内嵌模块全文（仅保留链接） |
| 使用相对路径链接 | 不删除已有的模块报告文件 |

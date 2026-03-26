# BUG 确认与修复方法论

> **适用范围**：BUG 修复阶段（引擎阶段 `bug_remediation`）。
> 本文档将原 3 个 Phase 文档和 3 个 Skill 文档的核心方法论整合为 3 个章节，
> 在一次引擎阶段执行中按顺序完成。定义文件和模板文件保持独立引用。

---

## Section 1: 验证存在性

### 输入

- `docs/risk_tasks/task_list.md`（含影响等级排序）。
- `docs/codearch/build_and_tests.md`（测试框架、目录结构、运行方式）。
- 按需的 `docs/codearch/modules/<module_name>.md`。

### 输出

| 产出 | 路径 | 必须 |
|------|------|------|
| 验证结果记录 | `docs/remediation/remediation_log.md` | ✅ |

每条任务须有验证结果：已确认 / 未复现 / 暂缓。格式符合 [remediation_output_structure](definitions/remediation_output_structure.md)。

### 任务清单

#### 任务 1: 按任务逐条编写验证测试并执行

1. 读取 `docs/risk_tasks/task_list.md`，按影响等级从高到低排序处理。
2. 读取 `docs/codearch/build_and_tests.md`，了解测试框架、目录结构与运行方式。
3. **每条任务**（最小上下文：单次仅加载当前任务相关模块报告）：
   - 根据「位置」打开对应文件与行范围。
   - 根据「关联模块」按需加载 `docs/codearch/modules/<module_name>.md`。
   - 阅读「推理依据」理解阶段二的分析路径。
   - 阅读「已排除的保护机制」**避免重复检查已排除的内容**。
   - **编写验证测试**：
     - 基于「需验证的前提假设」「建议验证方式」「复现思路」设计最小测试用例。
     - 测试目标：尝试触发疑似 BUG（如传入超长输入触发缓冲区溢出、并发执行触发竞态）。
     - 遵循工程现有测试框架约定（如 Google Test 的 `TEST()` 宏）。
     - 将测试文件放入 `test/verification/` 目录，文件名含任务编号（如 `verify_M5_test.cpp`）。
   - **运行验证测试**：
     - 编译并运行测试。
     - 判定：
       - 测试触发了 BUG（崩溃、错误输出、内存错误等）→ **已确认**。
       - 测试运行正常，BUG 未被触发 → **未复现**。
       - 测试因结构性原因无法编写或运行（需特定硬件、网络等）→ **暂缓**（附说明）。
   - **记录结果**：将验证结果、测试文件路径、测试名称写入 `docs/remediation/remediation_log.md`。
   - **knowledge_gap**：若验证过程中发现模块报告描述不足导致测试设计困难，在该字段记录缺失信息（见 [反馈操作约定](../definitions/feedback_protocol.md)）。

#### 验收自检

- 任务列表中每条任务均有验证结果。
- 每条任务均有对应的验证测试文件（或「暂缓」原因说明）。
- 所有验证测试已实际运行（非仅编写）。

---

## Section 2: 实施修复

### 输入

- Section 1 的验证结果（仅处理「已确认」任务）。
- `docs/risk_tasks/task_list.md`。
- `docs/remediation/remediation_log.md`。
- 按需的模块报告与 `docs/codearch/build_and_tests.md`。

### 输出

| 产出 | 路径 | 必须 |
|------|------|------|
| 源码修复 | 仓库源码（直接修改，当前分支） | ✅（对已确认任务） |
| 验证测试通过 | Section 1 的验证测试 | ✅（修复后须通过） |
| 全量回归通过 | 工程测试套件 | ✅（无新增失败） |

### 任务清单

#### 任务 1: 对每条已确认任务执行修复-验证循环

1. 筛选出「已确认」任务。
2. **每条已确认任务**执行以下循环：
   - **a. 定位与修复**：根据「位置」「推理依据」定位代码，实施修复。
   - **b. 运行验证测试**：修复后该测试应当 PASS（BUG 不再可触发）。
   - **c. 运行全量回归测试**：按 `docs/codearch/build_and_tests.md` 运行完整测试套件，确认无新增失败。
   - **d. 迭代**：若验证测试未通过或回归出现新失败，调整修复方案重复 b-c。
   - **e. 记录**：在 `docs/remediation/remediation_log.md` 中更新：
     - 修复描述（做了什么改动）。
     - 修复前验证测试结果（FAIL — BUG 存在）。
     - 修复后验证测试结果（PASS — BUG 已修复）。
     - 全量回归测试结果。
     - 修复涉及的文件列表。
     - **knowledge_gap（可选）**：若修复过程中发现模块报告描述不准确或缺失导致定位困难，在此记录。
3. 若本轮无「已确认」任务，在 remediation_log 中注明「本轮无可修复任务」。

#### 验收自检

- 所有已确认任务均已实施修复。
- 每条已修复任务的验证测试在修复后通过。
- 全量回归测试无新增失败。

---

## Section 3: 回归与归档

### 输入

- Section 1 的验证结果、Section 2 的修复结果。
- [remediation_output_structure](definitions/remediation_output_structure.md)。
- [remediation_log 模板](templates/remediation_log.md)。
- `docs/codearch/build_and_tests.md`。

### 输出

| 产出 | 路径 | 必须 |
|------|------|------|
| 修复摘要 | `docs/remediation/remediation_log.md` | ✅ |

### 任务清单

#### 任务 1: 运行全量回归测试

1. 按 `docs/codearch/build_and_tests.md` 运行全量测试套件（最终回归）。
2. 记录结果。若出现新失败，返回 Section 2 修复。

#### 任务 1.5: 测试代码归档

管理验证测试的生命周期——所有验证测试均保留在工程中：

1. **已确认（已修复）的任务**：
   - 将验证测试从 `test/verification/` 移入工程正式测试目录。
   - 按工程现有的测试命名约定重命名。
   - 确保移入后的测试能通过正常的测试运行命令执行。
   - 这些测试将作为**永久回归守护**。

2. **未复现的任务**：
   - 将验证测试**保留**在 `test/verification/` 目录中。
   - 可供人类审查验证逻辑是否充分。

3. **暂缓的任务**：
   - 保留在 `test/verification/` 或移入 `test/deferred/`，标注 `DEFERRED`。
   - 在测试文件头部添加注释说明暂缓原因。

4. **更新 remediation_log**：
   - 为每条任务记录「测试归档状态」：已集成 / 保留(验证) / 保留(暂缓)。
   - 对已集成的测试，记录最终在正式测试套件中的路径与测试名。

5. **运行最终全量测试**：归档完成后再次运行全量测试，确认集成后正常。

#### 任务 2: 汇总并定稿 remediation_log

1. 汇总每条任务的完整信息：验证结果、修复摘要、验证测试路径、修复前后测试结果、测试归档状态、修复涉及的文件列表。
2. 按 [remediation_log 模板](templates/remediation_log.md) 与 [remediation_output_structure](definitions/remediation_output_structure.md) 定稿。
3. 在 log 头部注明：本轮范围、完成日期、最终回归测试结果、已修复/未复现/暂缓数量汇总。

#### 验收检查

```bash
# 修复摘要文件存在
[ -f docs/remediation/remediation_log.md ] && echo "PASS" || echo "FAIL"

# 含验证结果与修复关键词
grep -q "验证结果\|已确认\|未复现\|暂缓\|修复" docs/remediation/remediation_log.md && echo "PASS" || echo "FAIL"

# 含验证测试路径
grep -q "验证测试路径\|test/verification\|verify_" docs/remediation/remediation_log.md && echo "PASS" || echo "FAIL"

# 含测试归档状态
grep -q "测试归档状态\|已集成\|保留" docs/remediation/remediation_log.md && echo "PASS" || echo "FAIL"
```

---

## 反馈

执行过程中若发现工程理解文档与代码不一致，按 [反馈操作约定](../definitions/feedback_protocol.md) 更新知识库。

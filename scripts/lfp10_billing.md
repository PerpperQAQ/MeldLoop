# 按供应商请求核对管理 Agent 的费用

在工作树根目录运行下面的命令。`usage.json` 采用项目已有 `historical-usage.json` 的结构，每笔请求包含 `provider_request`、`project`、`connection` 和整数 `tokens`。输入文件应限定到要核对的供应商账户和结算周期。

```sh
python3 scripts/lfp10_billing.py usage.json --statement supplier.csv
```

账单使用 UTF-8 CSV 表头 `provider_request,currency,actual_amount,tokens`。前三列必填，最后一列可选。`actual_amount` 填账单中的逐笔实际扣款，`currency` 使用对应三字母币种代码。有折扣、退款或多条明细的请求需先按账单规则核实净额，再导入可核对的一行。仅有账户总额时，逐笔费用待核。

命令按请求 ID 匹配。金额按币种分别小计，同一请求关联的两个任务共享一笔费用。实扣 0 有匹配明细，缺行或用量冲突的金额为 `null`。账单中范围外的请求只计行数。完整匹配返回 0，缺行或用量冲突返回 2，输入格式或重复行有误返回 1。暂缺账单时省略 `--statement`，可查看待核请求。命令只读取提供的文件，结果输出至终端。

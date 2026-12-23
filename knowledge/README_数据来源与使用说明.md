# KFC 门店客服 Agent 知识库资料包

> 用途：第二周 RAG 全链路的首批公开资料与模拟门店数据骨架。
> 整理日期：2026-12-23。
> 重要口径：本资料包只收录公开网页、官方条款入口和明确标注的模拟数据；不包含真实订单、真实门店内部 SOP、真实退款审批记录或未公开客服话术。

## 1. 目录结构

```text
kfc-knowledge-pack/
├── README_数据来源与使用说明.md
├── 01_官方服务条款/
│   ├── 01_肯德基宅急送服务使用条款.md
│   ├── 02_肯德基用户协议.md
│   └── 03_肯德基付费会员服务协议.md
├── 02_会员电子券发票/
│   ├── 01_肯德基会员常见问题.md
│   └── 02_肯德基WOW会员服务协议.md
├── 03_菜单活动营养/
│   ├── 01_菜单名称分类与公开活动字段.md
│   └── 02_百胜中国营养与健康公开信息.md
├── 04_公司经营数据/
│   └── 01_百胜中国年报与公开经营资料入口.md
├── 05_门店查询字段/
│   └── 01_门店查询公开字段与采集边界.md
└── 06_模拟门店数据/
    ├── store_001_门店规则_模拟.md
    ├── store_001_菜单与FAQ_模拟.md
    └── store_002_门店规则_模拟.md
```

## 2. 七类资料对应文件

| 序号 | 资料类型 | 建议文件 | 数据性质 | RAG 用途 |
|---|---|---|---|---|
| 1 | 宅急送服务条款 | `01_官方服务条款/01_肯德基宅急送服务使用条款.md` | 官方公开条款 | 外送范围、时间、费用、订餐、电子券、配送信息 |
| 2 | 会员常见问题 | `02_会员电子券发票/01_肯德基会员常见问题.md` | 官方公开 FAQ | V 金、优惠券、电子券、生日礼、发票、退款入口 |
| 3 | 电子券 / 发票 / 退款公开规则 | `02_会员电子券发票/01_肯德基会员常见问题.md`、`02_肯德基WOW会员服务协议.md`、`01_官方服务条款/03_肯德基付费会员服务协议.md` | 官方公开条款/FAQ | 电子券退款、发票开具、积分撤销、付费会员开票 |
| 4 | 菜单名称、分类、公开活动说明 | `03_菜单活动营养/01_菜单名称分类与公开活动字段.md` | 官方点餐页公开可见字段 | 菜单分类、商品名、价格展示、活动标签；价格需实时校验 |
| 5 | 营养成分公开页面 | `03_菜单活动营养/02_百胜中国营养与健康公开信息.md` | 官方可持续发展页面 | 营养政策、KPRO 卡路里标注、减盐减糖等宏观信息 |
| 6 | 百胜中国年报宏观经营数据 | `04_公司经营数据/01_百胜中国年报与公开经营资料入口.md` | 官方投资者关系资料 | 门店数量、品牌组合、财务与经营背景；不用于门店客服承诺 |
| 7 | 门店查询页面公开字段 | `05_门店查询字段/01_门店查询公开字段与采集边界.md` | 官方点餐页/门店页可见字段 | 门店名称、地址、自取/外送、菜单入口、门店编码等字段设计 |

## 3. 官方来源清单

| 资料 | URL | 备注 |
|---|---|---|
| 肯德基宅急送服务使用条款 | https://login.kfc.com.cn/CRM/superapp_wechat/lawprivacy.html?type=deliveryAgreement&from=app | 页面标注最新更新日期 2024-07-03 |
| 肯德基会员常见问题 | https://login.kfc.com.cn/CRM/superapp_wechat/lawprivacy.html?type=frequentQA&from=app | 含电子券退款、发票、客服电话 |
| 肯德基用户协议 | https://login.kfc.com.cn/CRM/superapp_wechat/lawprivacy.html?type=agreement&from=app | 页面标注最新更新日期 2024-07-03 |
| 肯德基 WOW 会员服务协议 | https://login.kfc.com.cn/CRM/superapp_wechat/lawprivacy.html?type=wowAgreement&from=app | 页面标注最新更新日期 2024-07-03 |
| 肯德基付费会员服务协议 | https://login.kfc.com.cn/CRM/superapp_wechat/protocol.html?type=primeNotes | 页面标注发布日期 2024-03-18，生效日期 2024-03-19 |
| 百胜中国营养与健康 | https://www.yumchina.com/sustainability/Food/Health | 官方可持续发展页面 |
| 百胜中国年报入口 | https://ir.yumchina.com/zh-hans/annual-reports/ | 含 2025、2024 等年报和可持续发展报告 |
| 肯德基官网联系页 | https://www.kfc.com.cn/contact.html | 公司地址与总机电话 |
| 肯德基点餐/门店页示例 | https://order.kfc.com.cn/preorder-taro/home?storeCode=NJG264 | 示例门店页，价格和菜单随门店/时间变化 |
| 肯德基点餐入口 | https://order.kfc.com.cn/ | 未定位时提示选择餐厅 |
| 肯德基手机网 | https://m.kfc.com.cn/#!/xh | 官方渠道提醒 |

## 4. 入库时必须保留的元数据

每个 Markdown chunk 建议至少带以下字段：

```json
{
  "doc_id": "kfc-delivery-agreement-20240703",
  "chunk_id": "kfc-delivery-agreement-20240703-001",
  "source": "https://login.kfc.com.cn/CRM/superapp_wechat/lawprivacy.html?type=deliveryAgreement&from=app",
  "source_title": "肯德基宅急送服务使用条款",
  "source_type": "official_terms",
  "published_or_updated_at": "2024-07-03",
  "fetched_at": "2026-12-23",
  "section": "1. 基本服务",
  "store_id": "ALL",
  "region": "CN",
  "language": "zh-CN",
  "confidence": "official_public",
  "is_simulation": false
}
```

模拟门店文档使用：

```json
{
  "doc_id": "store-001-rules-sim",
  "source_type": "simulated_store_doc",
  "store_id": "STORE_001",
  "is_simulation": true,
  "confidence": "simulated"
}
```

## 5. RAG 使用边界

1. **官方条款可以作为回答依据，但要标注来源和更新日期。**
2. **菜单、价格、活动、营业时间、库存、配送范围具有门店和时间差异，不能把示例页面数据当成全国统一事实。**
3. **退款、补餐、赔偿、发票、食品安全等动作属于高风险或需确认事项，Agent 只能解释公开规则和引导流程，不能自行承诺。**
4. **年报数据用于项目背景和宏观分析，不用于回答某一家门店的实时订单问题。**
5. **模拟门店数据必须显式标注 `is_simulation=true`，不能伪装成肯德基真实门店资料。**
6. **不要逆向私有接口、绕过登录/验证码/反爬，也不要抓取用户个人信息或真实订单。**

## 6. 建议的第二周入库顺序

1. 先入库 `01_官方服务条款` 和 `02_会员电子券发票`，这两类最适合客服问答。
2. 再入库 `03_菜单活动营养`，用于菜单分类和公开活动问题。
3. 然后入库 `05_门店查询字段`，作为门店数据结构设计参考。
4. 最后放入 `06_模拟门店数据`，用于验证 `store_id` 隔离、Top-K 检索和来源引用。
5. `04_公司经营数据` 可作为 README、项目背景和简历素材，不必优先进入客服 RAG。

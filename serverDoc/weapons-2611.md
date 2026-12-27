# 2611 武器与刷新核对表

基线：本地 `pc-2611-163` 的武器熟练度表、武器外观分类、自定义房 `cg-order.json`、物品译名和物品静态表。这里的「地面候选」和「空投候选」供维护者实机核对，不代表该版本每张地图或每种玩法的官方刷新表。特别是，自定义房中的可调选项不证明该枪在休闲模式默认地面刷新。

| 分类 | 普通地面 / 地图限定候选 | 常规空投候选 | 需要单独确认 |
| --- | --- | --- | --- |
| AR | AKM、AUG、Beryl M762、G36C、M416、K2、M16A4、Mk47 Mutant、QBZ、SCAR-L、ACE32 | Groza、FAMAS | G36C、QBZ、K2 的地图范围 |
| SR / 狩猎步枪 | Kar98k、M24、莫辛纳甘、Win94 | AWM、Lynx AMR | Win94、Lynx AMR 的地图范围 |
| DMR | Dragunov、SLR、Mini14、Mk12、QBU、SKS、VSS | Mk14 | QBU 的地图范围 |
| LMG | DP-28、M249、RPD | MG3 | DP-28、RPD 的地图范围；RPD 在自定义房有独立地面权重项 |
| SMG | PP-19 Bizon、JS9、MP5K、Tommy Gun、UMP、Micro UZI、Vector、MP9 | P90 | JS9、MP9、Bizon 的地图范围 |
| 霰弹枪 | S686、S12K、Sawed-off、S1897、O12 | — | DBS：有独立地面选项，但本地素材不能证明当前默认池；O12 的地图范围 |
| 手枪 | Deagle、P18C、P1911、P92、R1895、R45、Skorpion | — | R45 的地图范围 |

上表含熟练度表的 53 个常规枪械条目（含 DBS）；熟练度表另外 8 个条目如下：

- 特殊：十字弩、C4、Panzerfaust、迫击炮。
- 投掷：破片手雷、燃烧瓶、黏性炸弹、蓝圈手雷。

本地其他目录还列出：

- 信号枪、M79、REVO7（仅确认 `Item_Weapon_Revo7_C` 分类项，显示名及实际来源待确认）。
- 近战：平底锅、砍刀、镰刀、撬棍、镐。
- 其他投掷和特殊项：烟雾弹、震爆弹、诱饵弹、黑区信号烟雾弹、苹果、雪球、战争模式手雷变体。
- 专有枪械变体：Julie's Kar98k、Mad's QBU、Duncan's M416、Lunchmeat's AKM。拳击和踢击也有内部条目，但不是可刷新的武器。自定义房还有电击器、滑索类别，未据此认定它们是普通地面枪械。

## RPD 皮肤

- 武器：`Item_Weapon_RPD_C`；外观部位：`partdesc.rpd`；弹药：`Item_Ammo_762mm_C`；武器类别：`lmg`。
- 当前本地 `web/api/GetItemStaticDatasGzipped.gz.b64` 没有 RPD 皮肤记录。不要把武器本体 ID 当成可发放的 `itemdesc.*`。拿到同版本、原生资源实际支持的皮肤 ID 后，再考虑为已有存档单独做幂等补发。

## 刷新设置

休闲模式（`airoyale`）默认地图为艾伦格（大厅地图键 `erangel_airoyale`）。后续地面物资和空投刷新先以休闲艾伦格为基线，不直接沿用普通模式或其他地图的刷新表。

本地自定义房的选项表能确认全局物资比例 `ModifiedItemSpawnRatio`、类别倍率 `ItemSpawnCategory.*`、个别物品倍率 `ItemSpawnSubCategory.*`（如 `rpd`）、以及独立空投倍率 `MultiplierCarePackage`。地图选项 `MapId` 不等于地图轮换概率。自研运行端应把「匹配地图权重」「每张地图的物资点启用率」「地面物品权重」「空投池权重」分开；本轮不修改这些运行参数，也不假定知道官服数值。

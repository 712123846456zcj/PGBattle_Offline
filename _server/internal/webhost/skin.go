package webhost

import (
	"encoding/json"
	"fmt"
	"strings"

	"repubg.local/server/internal/player"
)

// skinDesc 是 GetSkinDesc 返回的一条外观描述（ItemDescId=null 表示基础外观，不绑定物品）。
//
// 前端 CreateskinComponent（chunk 381）按这些字段筛选：
//
//	男女各：face(类型×颜色)、hair(类型×颜色)、makeup(01.01)
//
// 选中后拼 Id：skindesc.<gender>.face.<type>.<color>，再走 changeCharacterEquips 提交。
type skinDesc struct {
	Id                    string `json:"Id"`
	Gender                string `json:"Gender"`
	SkinPart              string `json:"SkinPart"`
	Type                  string `json:"Type"`
	Color                 string `json:"Color"`
	PresetId              string `json:"PresetId"`
	BodyPresetId          any    `json:"BodyPresetId"`
	Rgb                   any    `json:"Rgb"`
	ItemDescId            any    `json:"ItemDescId"`
	SetId                 any    `json:"SetId"`
	IsContenderAppearance bool   `json:"IsContenderAppearance"`
	ReqContenderLv        int    `json:"ReqContenderLv"`
}

var skinFaceRgb = []string{"#cfa98d", "#e2bb9c", "#bd8f6d", "#8f6448"}
var skinHairRgb = []string{"#91835f", "#2f2a26", "#6b4a2f", "#b89b76"}

// baseSkinDescs 构造基础外观表（male/female × face 01.01..01.04 × hair 01.01..01.04 × makeup 01.01）。
//
// 预设名沿用前端默认类 xf.F 里的原生名（M_Face_01 / M_Hair_A_01 / M_Hair_O_07 / M_NudeBody_01），
// 颜色只改 Rgb 与 Id，避免未知名导致原生角色模型回退。
func baseSkinDescs() []skinDesc {
	out := make([]skinDesc, 0, 34)
	kinds := []struct{ gender, face, hair, makeup, body string }{
		{"male", "M_Face_01", "M_Hair_A_01", "M_Hair_O_07", "M_NudeBody_01"},
		{"female", "F_Face_01", "F_Hair_A_01", "F_Hair_O_07", "F_NudeBody_01"},
	}
	for _, k := range kinds {
		for i, rgb := range skinFaceRgb {
			c := fmt.Sprintf("%02d", i+1)
			out = append(out, skinDesc{
				Id: "skindesc." + k.gender + ".face.01." + c, Gender: k.gender, SkinPart: "face",
				Type: "01", Color: c, PresetId: k.face, BodyPresetId: k.body, Rgb: rgb,
			})
		}
		for i, rgb := range skinHairRgb {
			c := fmt.Sprintf("%02d", i+1)
			out = append(out, skinDesc{
				Id: "skindesc." + k.gender + ".hair.01." + c, Gender: k.gender, SkinPart: "hair",
				Type: "01", Color: c, PresetId: k.hair, Rgb: rgb,
			})
		}
		out = append(out, skinDesc{
			Id: "skindesc." + k.gender + ".makeup.01.01", Gender: k.gender, SkinPart: "makeup",
			Type: "01", Color: "01", PresetId: k.makeup,
		})
	}
	return out
}

var skinDescs = baseSkinDescs()

// contenderSkinDescs 为工坊「竞争者」外观集合补 SetId 描述。
//
// 前端 chunk 3142 的 updateContenderPreview 取 ContenderProgressSpec.PreviewSkinSetId，
// 调 main.js 模块 50061 的 F1(skinDescs, SetId, PreviewHairDescId)：
//
//	const set = descs.filter(d => d.SetId === SetId);
//	const face = set.find(d => d.SkinPart === "face");
//	const hair = descs.find(d => d.Id === PreviewHairDescId) ?? set.find(hair) ?? fallback;
//	const makeup = set.find(makeup) ?? fallback;
//	... isGenderMale = face?.Gender === "male" ...
//
// 没有 SetId 相同的脸型描述时 face 为 undefined，读 .Gender 直接抛 TypeError。
// 真实客户端这里拿的是服务端 GetSkinDesc 里整套竞争者外观（SetId=集合名）。
func (h *host) contenderSkinDescs() []skinDesc {
	h.istaticOnce.Do(h.loadItemStatic)
	h.imu.RLock()
	defer h.imu.RUnlock()
	if len(h.contenderSkins) == 0 {
		return nil
	}
	out := make([]skinDesc, 0, len(h.contenderSkins)*3)
	for _, c := range h.contenderSkins {
		gender := "female"
		if strings.Contains(c.HairId, ".male.") {
			gender = "male"
		}
		facePreset, bodyPreset, hairPreset, makeupPreset := "F_Face_01", "F_NudeBody_01", "F_Hair_A_01", "F_Hair_O_07"
		rgb := skinFaceRgb[0]
		if gender == "male" {
			facePreset, bodyPreset, hairPreset, makeupPreset = "M_Face_01", "M_NudeBody_01", "M_Hair_A_01", "M_Hair_O_07"
		}
		out = append(out,
			skinDesc{
				Id: "skindesc." + gender + ".face." + c.SetId, Gender: gender, SkinPart: "face",
				Type: "01", Color: "01", PresetId: facePreset, BodyPresetId: bodyPreset, Rgb: rgb,
				SetId: c.SetId, IsContenderAppearance: true,
			},
			skinDesc{
				Id: "skindesc." + gender + ".makeup." + c.SetId, Gender: gender, SkinPart: "makeup",
				Type: "01", Color: "01", PresetId: makeupPreset, SetId: c.SetId, IsContenderAppearance: true,
			},
		)
		hair := skinDesc{
			Id: c.HairId, Gender: gender, SkinPart: "hair", Type: "01", Color: "01",
			PresetId: hairPreset, Rgb: skinHairRgb[0], SetId: c.SetId, IsContenderAppearance: true,
		}
		// PreviewHairDescId 形如 skindesc.female.hair.137.01：原样回显 Type/Color，真实客户端按 Id 查。
		parts := strings.Split(c.HairId, ".")
		if len(parts) >= 5 {
			hair.Type, hair.Color = parts[len(parts)-2], parts[len(parts)-1]
		}
		out = append(out, hair)
	}
	return out
}

// skinDescByID 按 Id 找外观描述。
func skinDescByID(id string) (skinDesc, bool) {
	for _, d := range skinDescs {
		if d.Id == id {
			return d, true
		}
	}
	return skinDesc{}, false
}

// skinDataEquips 把 changeCharacterEquips 第三参数（{Face,Hair,Makeup,Gender,Presets}）转成三条外观装备。
func skinDataEquips(args []json.RawMessage) []player.Equip {
	raw := rawArg(args, 2)
	if raw == nil {
		return nil
	}
	var sd map[string]any
	if json.Unmarshal(raw, &sd) != nil {
		return nil
	}
	ids := []struct {
		key  string
		part string
	}{
		{"Face", "face"}, {"Hair", "hair"}, {"Makeup", "makeup"},
	}
	out := make([]player.Equip, 0, 3)
	for _, it := range ids {
		v, _ := sd[it.key].(string)
		if v == "" {
			continue
		}
		desc, ok := skinDescByID(v)
		if !ok {
			continue
		}
		eq := player.Equip{
			PartDescId: "partdesc." + it.part,
			SkinDescId: desc.Id,
			PresetId:   desc.PresetId,
		}
		if b, ok := desc.BodyPresetId.(string); ok {
			eq.BodyPresetId = b
		}
		out = append(out, eq)
	}
	return out
}

// isSkinEquip 判断一条装备是否是外观（脸/发型/妆容）条目。
func isSkinEquip(eq player.Equip) bool {
	switch eq.PartDescId {
	case "partdesc.face", "partdesc.hair", "partdesc.makeup":
		return true
	}
	return strings.HasPrefix(eq.SkinDescId, "skindesc.")
}

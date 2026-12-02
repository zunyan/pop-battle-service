package gamemap

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"time"

	"pop-battle-service/pkg/typings"
)

// 地图未声明道具的可破坏箱子，以该概率随机藏一件道具，保证对局内道具供给
const randomPropChance = 0.12

// TGameMapBlock 地图栅格
type TGameMapBlock struct {
	Floor      string `json:"floor"`
	Top        string `json:"top"`
	CanDestory bool   `json:"candestory"`
	Prop       string `json:"prop"` // 地图声明的箱子道具（item_61 药水 / item_62 泡泡 / item_63 鞋子）

	Bubble *typings.TGameBubble // 该格当前泡泡
	Box    *typings.TGameBox    // 该格障碍（箱子或不可破坏物），未破坏
	Item   *typings.TGameItem   // 破箱后躺在地上等待拾取的道具
}

// parsePropEnum 将地图道具贴图编号映射为道具枚举；未知编号随机返回一种道具
func parsePropEnum(rng *rand.Rand, prop string) typings.TGamePropEnum {
	switch prop {
	case "item_61":
		return typings.TGamePropEnum_LOTION
	case "item_62":
		return typings.TGamePropEnum_BUBBLES
	case "item_63":
		return typings.TGamePropEnum_SHOSE
	default:
		switch rng.Intn(3) {
		case 0:
			return typings.TGamePropEnum_SHOSE
		case 1:
			return typings.TGamePropEnum_LOTION
		default:
			return typings.TGamePropEnum_BUBBLES
		}
	}
}

// GetGameMap 每局独立解析一份地图，返回（箱子列表, 出生点列表, 地图栅格）。
// 注意：所有非空 top（含 b1/stone 等不可破坏物）都会生成 TGameBox，
// 客户端依赖 sync 中的箱子列表决定遮挡块的保留与移除，不可只生成可破坏箱子。
func GetGameMap() ([]*typings.TGameBox, [][]int, [][]*TGameMapBlock) {
	buf, fileError := os.ReadFile("./priate.json")
	if fileError != nil {
		fmt.Println("读取地图失败:", fileError)
		return nil, nil, nil
	}

	var gamemap [][]*TGameMapBlock
	if err := json.Unmarshal(buf, &gamemap); err != nil {
		fmt.Println("解析地图失败:", err)
		return nil, nil, nil
	}

	rng := rand.New(rand.NewSource(time.Now().UnixNano()))

	boxs := []*typings.TGameBox{}
	roles := [][]int{}
	for y, line := range gamemap {
		for x, block := range line {
			block.Bubble = nil
			if block.Top == "role" {
				roles = append(roles, []int{x, y})
			} else if block.Top != "" {
				// 道具只藏在可破坏的箱子里：优先使用地图声明，未声明则以小概率随机
				prop := typings.TGamePropEnum(typings.TGamePropEnum_NONE)
				if block.CanDestory {
					if block.Prop != "" {
						prop = parsePropEnum(rng, block.Prop)
					} else if rng.Float64() < randomPropChance {
						prop = parsePropEnum(rng, "") // 随机一种
					}
				}
				box := &typings.TGameBox{
					Gridx:  x,
					Gridy:  y,
					Status: false,
					Props:  prop,
				}
				boxs = append(boxs, box)
				block.Box = box
			}
		}
	}

	return boxs, roles, gamemap
}

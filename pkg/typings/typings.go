package typings

import "time"

const (
	ROOM_STATUS_WAITING = 0
	ROOM_STATUS_IN_GAME = 1

	// 用户状态
	PLAYER_STATUS_PENDING = 0
	PLAYER_STATUS_READY   = 1
)

// TGameRole 支持的角色
const (
	ROLE_MARID = "role_marid"
	ROLE_BUZZI = "role_buzzi"
	ROLE_DAO   = "role_dao"
	ROLE_CAPPI = "role_cappi"
)

type Player struct {
	Name     string `json:"name"`
	Role     string `json:"role"` // 角色，目前支持的角色仅有 4个， 查看 ROLE_MARID, ROLE_BUZZI, ROLE_DAO, ROLE_CAPPI
	Status   int    `json:"status"`
	IsMaster bool   `json:"isMaster"`
}

type Room struct {
	Id          string    `json:"id"`
	Name        string    `json:"name"`
	Players     []*Player `json:"players"`
	TotalPlayer int       `json:"totalPlayer"`
	Status      int       `json:"status"`
}

// TGamePropEnum 道具枚举（数值与前端 global.d.ts 的 TGamePropEnum 保持一致）
const (
	TGamePropEnum_NONE    = 0
	TGamePropEnum_SHOSE   = 1 // 鞋子：移动速度 +0.4 格/秒
	TGamePropEnum_LOTION  = 2 // 药水：泡泡威力 +1
	TGamePropEnum_BUBBLES = 3 // 泡泡：可同时放置泡泡数 +1
)

type TGamePropEnum uint

// TGameBox 可破坏箱子（含藏匿的道具）
type TGameBox struct {
	Gridx        int           `json:"gridX"`
	Gridy        int           `json:"gridY"`
	Status       bool          `json:"status"` // 是否已经被炸开
	Props        TGamePropEnum `json:"props"`  // 箱子被炸开后掉落的道具，0 表示无道具
	Hasdestoryed bool          `json:"-"`
}

type TGamePlayerStatus = uint

const (
	TGamePlayerStatus_ALIVE = 1
	TGamePlayerStatus_DEAD  = 2
)

// TGamePlayerMoveTarget 移动朝向
const (
	TGamePlayerMoveTarget_Left  = "Left"
	TGamePlayerMoveTarget_Right = "Right"
	TGamePlayerMoveTarget_Up    = "Up"
	TGamePlayerMoveTarget_Down  = "Down"
	TGamePlayerMoveTarget_None  = "None"
)

// TGamePlayer 对局内玩家。坐标为中心点像素坐标，speed 单位为格/秒。
// 客户端本地预测自身移动，服务端按 acceptMove 的容差校验后接受（详见 CLAUDE.md 网络同步契约）。
type TGamePlayer struct {
	X          float64           `json:"x"`
	Y          float64           `json:"y"`
	Gridx      int               `json:"gridX"`
	Gridy      int               `json:"gridY"`
	Name       string            `json:"name"`
	Status     TGamePlayerStatus `json:"status"`
	Speed      float64           `json:"speed"`      // 移动速度，格/秒
	Power      int               `json:"power"`      // 泡泡威力（水流格数）
	Bubbles    int               `json:"bubbles"`    // 最大可同时放置的泡泡数
	MoveTarget string            `json:"moveTarget"` // 移动方向 Left, Right, Up, Down, None
	Role       string            `json:"role"`
	ShieldMs   int64             `json:"shieldMs"` // 剩余出生保护毫秒（由 getSyncData 时计算）

	// 以下字段不参与序列化
	LastMoveAt  time.Time `json:"-"`
	ShieldUntil time.Time `json:"-"`
}

// TGamePlayerMove 客户端上报的移动意图（20Hz，仅变化时发送）
type TGamePlayerMove struct {
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Gridx      int     `json:"gridX"`
	Gridy      int     `json:"gridY"`
	MoveTarget string  `json:"moveTarget"`
}

// TGameBubble 场上的泡泡。Hasdestoryed 为内部标记（已爆炸/已被连锁引爆）。
type TGameBubble struct {
	Gridx        int       `json:"gridX"`
	Gridy        int       `json:"gridY"`
	Power        int       `json:"power"`
	Owner        string    `json:"owner"` // 放置者名字，用于计算放置上限
	CreateTime   int64     `json:"-"`     // 兼容旧字段，已废弃
	ExpireAt     time.Time `json:"-"`     // 引信到期时间，由服务端 tick 检查
	Hasdestoryed bool      `json:"-"`
}

// TGameBoomBubble 一次爆炸的水流范围
type TGameBoomBubble struct {
	Gridx  int `json:"gridX"`
	Gridy  int `json:"gridY"`
	Left   int `json:"left"`
	Right  int `json:"right"`
	Top    int `json:"top"`
	Bottom int `json:"bottom"`
}

// TGameItem 掉落在地上等待拾取的道具
type TGameItem struct {
	Gridx int           `json:"gridX"`
	Gridy int           `json:"gridY"`
	Props TGamePropEnum `json:"props"`
}

// TGameBoomEvent 爆炸瞬间的表现事件（客户端据此立即播放爆炸动画）
type TGameBoomEvent struct {
	Booms         []*TGameBoomBubble `json:"booms"`
	BrokenBoxes   []*TGameItem       `json:"brokenBoxes"`   // 被炸毁的箱子坐标（复用坐标结构）
	RevealedItems []*TGameItem       `json:"revealedItems"` // 破箱后露出的道具
	DeadPlayers   []string           `json:"deadPlayers"`   // 本波火焰击杀的玩家
}

// TGameSyncPack sync 事件全量快照（15Hz）
type TGameSyncPack struct {
	Props      []*TGameBox    `json:"props"`
	Players    []*TGamePlayer `json:"players"`
	Bubbles    []*TGameBubble `json:"bubbles"`
	Items      []*TGameItem   `json:"items"`
	TimeLeftMs int64          `json:"timeLeftMs"` // 对局剩余毫秒
}

// TGameGameOver 对局结束。Winner 为 "" 表示平局（同归于尽或超时）。
type TGameGameOver struct {
	Winner string `json:"winner"`
}

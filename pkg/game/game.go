package game

import (
	"errors"
	"log"
	"math"
	"sync"
	"time"

	"pop-battle-service/pkg/gamemap"
	"pop-battle-service/pkg/store"
	"pop-battle-service/pkg/typings"

	socketio "github.com/googollee/go-socket.io"
)

// ── 对局调参区 ────────────────────────────────────────────────
const (
	GRID_SIZE = 40 // 单格像素尺寸（与前端 constant.ts GRID_WIDTH 一致）
	MAP_COLS  = 15 // 地图横向格数
	MAP_ROWS  = 13 // 地图纵向格数

	TickInterval    = 50 * time.Millisecond // 模拟 tick 频率 20Hz
	SyncInterval    = 66 * time.Millisecond // sync 快照广播频率 15Hz（严禁按消息逐条全量广播）
	BubbleFuse      = 2 * time.Second       // 泡泡引信时长
	SpawnShield     = 3 * time.Second       // 出生保护时长
	GameTimeLimit   = 180 * time.Second     // 对局总时长，超时判平局
	MoveAcceptSlack = 24.0                  // 位置上报容差（像素）：抵消网络抖动，仅拦截瞬移/超速
	MaxMoveDt       = 0.3                   // 位移校验的时间增量上限（秒），防断线后首包瞬移

	SpeedBase    = 3.0 // 初始速度 格/秒
	SpeedPerShoe = 0.4 // 每双鞋提速 格/秒
	SpeedCap     = 6.0
	PowerBase    = 1 // 初始威力
	PowerCap     = 8
	BubbleBase   = 1 // 初始可同时放置泡泡数
	BubbleCap    = 6
)

var (
	gameMap   map[string]*Game
	gameMapMu sync.RWMutex
	mserver   *socketio.Server
)

func Init() func(server *socketio.Server) {
	gameMap = map[string]*Game{}
	return link
}

func link(server *socketio.Server) {
	mserver = server

	// 加入对局（重连也会走这里，立即补发一份全量快照）
	server.OnConnect("/game", func(s socketio.Conn) error {
		url := s.URL()
		roomId := url.Query().Get("roomId")
		username := url.Query().Get("username")

		g := getGame(roomId)
		if g == nil {
			return errors.New("对局信息不存在")
		}

		s.Join(roomId)
		log.Println(username, "加入对局")
		s.Emit("sync", g.snapshot())
		return nil
	})

	// 对局中断线视为出局，可能触发胜负结算
	server.OnDisconnect("/game", func(s socketio.Conn, reason string) {
		url := s.URL()
		roomId := url.Query().Get("roomId")
		username := url.Query().Get("username")
		PlayerLeft(roomId, username)
	})

	// 客户端移动上报：本地预测 + 服务端容差校验（详见 CLAUDE.md 网络同步契约）
	server.OnEvent("/game", "move", func(s socketio.Conn, m typings.TGamePlayerMove) {
		url := s.URL()
		roomId := url.Query().Get("roomId")
		username := url.Query().Get("username")
		if g := getGame(roomId); g != nil {
			g.acceptMove(username, m)
		}
	})

	// 放置泡泡
	server.OnEvent("/game", "putBubbles", func(s socketio.Conn) {
		url := s.URL()
		roomId := url.Query().Get("roomId")
		username := url.Query().Get("username")
		if g := getGame(roomId); g != nil {
			g.tryPlaceBubble(username)
		}
	})
}

func getGame(roomId string) *Game {
	gameMapMu.RLock()
	defer gameMapMu.RUnlock()
	return gameMap[roomId]
}

// ── 对局状态 ──────────────────────────────────────────────────

type Game struct {
	mu        sync.Mutex
	RoomId    string
	GameMap   [][]*gamemap.TGameMapBlock
	Players   []*typings.TGamePlayer
	Bubbles   []*typings.TGameBubble
	Items     []*typings.TGameItem
	CreatedAt time.Time
	EndAt     time.Time
	Over      bool
}

// PlayerLeft 玩家中途退出（断线/离开房间）视为出局，供 room 包调用
func PlayerLeft(roomId, username string) {
	if g := getGame(roomId); g != nil {
		g.eliminate(username)
	}
}

// eliminate 将玩家标记为出局并检查胜负
func (g *Game) eliminate(username string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Over {
		return
	}
	if p := g.getPlayerByName(username); p != nil && p.Status == typings.TGamePlayerStatus_ALIVE {
		p.Status = typings.TGamePlayerStatus_DEAD
		log.Println(username, "退出对局，判负")
	}
	// 对局未结束时广播一次，让其他人看到该玩家已出局
	if !g.checkOverLocked(time.Now()) {
		g.broadcastSyncLocked()
	}
}

// CreateGame 由 room 包在对局开始时调用
func CreateGame(room *typings.Room) {
	_, roles, mymap := gamemap.GetGameMap()
	if mymap == nil || len(roles) == 0 {
		log.Println("创建对局失败：地图数据无效")
		return
	}

	now := time.Now()
	players := []*typings.TGamePlayer{}
	for i, p := range room.Players {
		if i >= len(roles) {
			break // 出生点最多 4 个
		}
		players = append(players, &typings.TGamePlayer{
			Gridx:      roles[i][0],
			Gridy:      roles[i][1],
			X:          float64(roles[i][0]*GRID_SIZE + GRID_SIZE/2),
			Y:          float64(roles[i][1]*GRID_SIZE + GRID_SIZE/2),
			Name:       p.Name,
			Status:     typings.TGamePlayerStatus_ALIVE,
			Speed:      SpeedBase,
			Power:      PowerBase,
			Bubbles:    BubbleBase,
			MoveTarget: typings.TGamePlayerMoveTarget_None,
			Role:       p.Role,

			ShieldUntil: now.Add(SpawnShield),
			LastMoveAt:  now,
		})
	}

	g := &Game{
		RoomId:    room.Id,
		GameMap:   mymap,
		Players:   players,
		Bubbles:   []*typings.TGameBubble{},
		Items:     []*typings.TGameItem{},
		CreatedAt: now,
		EndAt:     now.Add(GameTimeLimit),
	}

	gameMapMu.Lock()
	gameMap[room.Id] = g
	gameMapMu.Unlock()

	go g.run()
}

// run 对局主循环：20Hz 模拟 + 15Hz 广播
func (g *Game) run() {
	tickT := time.NewTicker(TickInterval)
	syncT := time.NewTicker(SyncInterval)
	defer tickT.Stop()
	defer syncT.Stop()

	for {
		select {
		case <-tickT.C:
			if g.tick() {
				return
			}
		case <-syncT.C:
			g.broadcastSync()
		}
	}
}

// tick 一次模拟步进；返回 true 表示对局已结束，主循环退出
func (g *Game) tick() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Over {
		return true
	}
	now := time.Now()

	g.explodeDueBubbles(now)
	g.pickupItems()

	return g.checkOverLocked(now)
}

// checkOverLocked 胜负与超时判定（调用方持有 mu）；结算时广播并清理
func (g *Game) checkOverLocked(now time.Time) bool {
	alive := 0
	winner := ""
	for _, p := range g.Players {
		if p.Status == typings.TGamePlayerStatus_ALIVE {
			alive++
			winner = p.Name
		}
	}
	if len(g.Players) >= 2 && alive <= 1 {
		if alive == 0 {
			winner = "" // 同归于尽，平局
		}
		g.finishLocked(winner)
		return true
	}
	if now.After(g.EndAt) {
		g.finishLocked("") // 超时平局
		return true
	}
	return false
}

// finishLocked 结束对局：广播结果、重置房间、注销对局（调用方持有 mu）
func (g *Game) finishLocked(winner string) {
	g.Over = true
	log.Println("对局结束", g.RoomId, "胜者:", winner)
	mserver.BroadcastToRoom("/game", g.RoomId, "gameOver", &typings.TGameGameOver{Winner: winner})
	g.broadcastSyncLocked()

	store.ResetRoom(g.RoomId)

	gameMapMu.Lock()
	delete(gameMap, g.RoomId)
	gameMapMu.Unlock()
}

func (g *Game) broadcastSync() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.broadcastSyncLocked()
}

func (g *Game) broadcastSyncLocked() {
	mserver.BroadcastToRoom("/game", g.RoomId, "sync", g.getSyncDataLocked())
}

// ── 移动上报（客户端预测 + 服务端容差校验） ────────────────────

func (g *Game) acceptMove(username string, m typings.TGamePlayerMove) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Over {
		return
	}
	p := g.getPlayerByName(username)
	if p == nil || p.Status != typings.TGamePlayerStatus_ALIVE {
		return
	}

	now := time.Now()
	dt := now.Sub(p.LastMoveAt).Seconds()
	if dt <= 0 {
		dt = TickInterval.Seconds()
	}
	if dt > MaxMoveDt {
		dt = MaxMoveDt
	}

	maxDist := p.Speed*GRID_SIZE*dt + MoveAcceptSlack
	dx, dy := m.X-p.X, m.Y-p.Y
	if math.Hypot(dx, dy) > maxDist {
		// 超出可容忍范围（瞬移/超速/穿墙），拒绝该次上报；
		// 客户端偏差超过吸附阈值时会自动回正到服务端位置
		log.Printf("拒绝异常移动 %s: Δ=%.1f max=%.1f", username, math.Hypot(dx, dy), maxDist)
		return
	}

	p.X = clamp(m.X, GRID_SIZE/2, MAP_COLS*GRID_SIZE-GRID_SIZE/2)
	p.Y = clamp(m.Y, GRID_SIZE/2, MAP_ROWS*GRID_SIZE-GRID_SIZE/2)
	p.Gridx = clampInt(int(math.Floor(p.X/GRID_SIZE)), 0, MAP_COLS-1)
	p.Gridy = clampInt(int(math.Floor(p.Y/GRID_SIZE)), 0, MAP_ROWS-1)
	if isValidMoveTarget(m.MoveTarget) {
		p.MoveTarget = m.MoveTarget
	}
	p.LastMoveAt = now
}

// ── 泡泡放置 ──────────────────────────────────────────────────

func (g *Game) tryPlaceBubble(username string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Over {
		return
	}
	p := g.getPlayerByName(username)
	if p == nil || p.Status != typings.TGamePlayerStatus_ALIVE {
		return
	}

	// 上限校验：本人未引爆的泡泡数
	owned := 0
	for _, b := range g.Bubbles {
		if b.Owner == p.Name && !b.Hasdestoryed {
			owned++
		}
	}
	if owned >= p.Bubbles {
		return
	}

	if p.Gridy < 0 || p.Gridy >= len(g.GameMap) || p.Gridx < 0 || p.Gridx >= len(g.GameMap[0]) {
		return
	}
	grid := g.GameMap[p.Gridy][p.Gridx]
	if grid.Bubble != nil || grid.Box != nil || grid.Item != nil {
		return
	}

	grid.Bubble = &typings.TGameBubble{
		Gridx:    p.Gridx,
		Gridy:    p.Gridy,
		Power:    p.Power,
		Owner:    p.Name,
		ExpireAt: time.Now().Add(BubbleFuse),
	}
	g.Bubbles = append(g.Bubbles, grid.Bubble)
}

// ── 爆炸模拟 ──────────────────────────────────────────────────

// boomCtx 一次爆炸批次的上下文（可能包含连锁引爆的多个泡泡）
type boomCtx struct {
	queue     []*typings.TGameBubble
	processed map[*typings.TGameBubble]bool
	booms     []*typings.TGameBoomBubble
	broken    []*typings.TGameItem // 被炸毁的箱子坐标
	revealed  []*typings.TGameItem // 破箱露出的道具
	flames    map[[2]int]bool      // 本波火焰覆盖的所有格子
}

// explodeDueBubbles 引爆所有到期的泡泡及其连锁泡泡，结算火焰伤害与掉落
func (g *Game) explodeDueBubbles(now time.Time) {
	ctx := &boomCtx{
		processed: map[*typings.TGameBubble]bool{},
		flames:    map[[2]int]bool{},
		booms:     []*typings.TGameBoomBubble{},
		broken:    []*typings.TGameItem{},
		revealed:  []*typings.TGameItem{},
	}
	for _, b := range g.Bubbles {
		if !now.Before(b.ExpireAt) {
			ctx.queue = append(ctx.queue, b)
		}
	}
	if len(ctx.queue) == 0 {
		return
	}

	for len(ctx.queue) > 0 {
		b := ctx.queue[0]
		ctx.queue = ctx.queue[1:]
		if ctx.processed[b] {
			continue
		}
		ctx.processed[b] = true
		b.Hasdestoryed = true

		grid := g.GameMap[b.Gridy][b.Gridx]
		if grid != nil && grid.Bubble == b {
			grid.Bubble = nil
		}

		left := g.ray(b, ctx, -1, 0)
		right := g.ray(b, ctx, 1, 0)
		top := g.ray(b, ctx, 0, -1)
		bottom := g.ray(b, ctx, 0, 1)

		ctx.booms = append(ctx.booms, &typings.TGameBoomBubble{
			Gridx: b.Gridx, Gridy: b.Gridy,
			Left: left, Right: right, Top: top, Bottom: bottom,
		})
		ctx.flames[[2]int{b.Gridx, b.Gridy}] = true
		for i := 1; i <= left; i++ {
			ctx.flames[[2]int{b.Gridx - i, b.Gridy}] = true
		}
		for i := 1; i <= right; i++ {
			ctx.flames[[2]int{b.Gridx + i, b.Gridy}] = true
		}
		for i := 1; i <= top; i++ {
			ctx.flames[[2]int{b.Gridx, b.Gridy - i}] = true
		}
		for i := 1; i <= bottom; i++ {
			ctx.flames[[2]int{b.Gridx, b.Gridy + i}] = true
		}
	}

	// 从列表移除全部已销毁泡泡
	rest := g.Bubbles[:0]
	for _, b := range g.Bubbles {
		if !b.Hasdestoryed {
			rest = append(rest, b)
		}
	}
	g.Bubbles = rest

	// 摘除被毁箱子（保持整波爆炸期间箱子仍阻挡水流的经典规则）
	for _, it := range ctx.broken {
		g.GameMap[it.Gridy][it.Gridx].Box = nil
	}

	// 火焰致死判定（出生保护期内免疫）
	dead := []string{}
	for _, p := range g.Players {
		if p.Status != typings.TGamePlayerStatus_ALIVE {
			continue
		}
		if now.Before(p.ShieldUntil) {
			continue
		}
		if ctx.flames[[2]int{p.Gridx, p.Gridy}] {
			p.Status = typings.TGamePlayerStatus_DEAD
			dead = append(dead, p.Name)
			log.Println(p.Name, "被火焰击中，出局")
		}
	}

	if len(ctx.booms) > 0 {
		mserver.BroadcastToRoom("/game", g.RoomId, "boom", &typings.TGameBoomEvent{
			Booms:         ctx.booms,
			BrokenBoxes:   ctx.broken,
			RevealedItems: ctx.revealed,
			DeadPlayers:   dead,
		})
	}
}

// ray 沿 (stepX, stepY) 方向计算水流长度。
// 规则：不可破坏物阻挡；可破坏箱被摧毁并截断水流；连锁泡泡被引爆并截断水流（经典规则）。
func (g *Game) ray(b *typings.TGameBubble, ctx *boomCtx, stepX, stepY int) int {
	length := 0
	x, y := b.Gridx, b.Gridy
	for {
		x += stepX
		y += stepY
		if x < 0 || x >= len(g.GameMap[0]) || y < 0 || y >= len(g.GameMap) {
			return length
		}
		cell := g.GameMap[y][x]
		if !cell.CanDestory {
			return length
		}
		if cell.Bubble != nil {
			if !ctx.processed[cell.Bubble] {
				ctx.queue = append(ctx.queue, cell.Bubble)
				ctx.processed[cell.Bubble] = true
				cell.Bubble.Hasdestoryed = true
			}
			cell.Bubble = nil
			return length
		}
		if cell.Box != nil {
			if !cell.Box.Hasdestoryed {
				cell.Box.Hasdestoryed = true
				cell.Box.Status = true
				length++
				ctx.broken = append(ctx.broken, &typings.TGameItem{Gridx: x, Gridy: y})
				if item := g.revealItem(x, y, cell.Box.Props); item != nil {
					ctx.revealed = append(ctx.revealed, item)
				}
			}
			return length
		}
		length++
		if length >= b.Power {
			return length
		}
	}
}

// revealItem 破箱后在原地放置掉落道具
func (g *Game) revealItem(x, y int, prop typings.TGamePropEnum) *typings.TGameItem {
	if prop == typings.TGamePropEnum_NONE {
		return nil
	}
	cell := g.GameMap[y][x]
	if cell.Item != nil {
		return nil
	}
	item := &typings.TGameItem{Gridx: x, Gridy: y, Props: prop}
	cell.Item = item
	g.Items = append(g.Items, item)
	return item
}

// ── 道具拾取 ──────────────────────────────────────────────────

func (g *Game) pickupItems() {
	for _, p := range g.Players {
		if p.Status != typings.TGamePlayerStatus_ALIVE {
			continue
		}
		if p.Gridy < 0 || p.Gridy >= len(g.GameMap) || p.Gridx < 0 || p.Gridx >= len(g.GameMap[0]) {
			continue
		}
		cell := g.GameMap[p.Gridy][p.Gridx]
		if cell.Item == nil {
			continue
		}
		item := cell.Item
		cell.Item = nil
		for i, it := range g.Items {
			if it == item {
				g.Items = append(g.Items[:i], g.Items[i+1:]...)
				break
			}
		}

		switch item.Props {
		case typings.TGamePropEnum_SHOSE:
			if p.Speed < SpeedCap {
				p.Speed = math.Min(SpeedCap, p.Speed+SpeedPerShoe)
			}
		case typings.TGamePropEnum_LOTION:
			if p.Power < PowerCap {
				p.Power++
			}
		case typings.TGamePropEnum_BUBBLES:
			if p.Bubbles < BubbleCap {
				p.Bubbles++
			}
		}
		log.Printf("%s 拾取道具 %d (speed=%.1f power=%d bubbles=%d)", p.Name, item.Props, p.Speed, p.Power, p.Bubbles)
	}
}

// ── 快照 ──────────────────────────────────────────────────────

// snapshot 对外发一份带锁的快照（连接建立时单播用）
func (g *Game) snapshot() *typings.TGameSyncPack {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.getSyncDataLocked()
}

// getSyncDataLocked 构建全量快照。玩家结构体逐份拷贝，序列化不与 tick 竞争（调用方持有 mu）。
func (g *Game) getSyncDataLocked() *typings.TGameSyncPack {
	boxs := []*typings.TGameBox{}
	for _, line := range g.GameMap {
		for _, block := range line {
			if block.Box != nil && !block.Box.Hasdestoryed {
				boxs = append(boxs, block.Box)
			}
		}
	}

	now := time.Now()
	players := make([]*typings.TGamePlayer, len(g.Players))
	for i, p := range g.Players {
		cp := *p
		cp.ShieldMs = p.ShieldUntil.Sub(now).Milliseconds()
		if cp.ShieldMs < 0 {
			cp.ShieldMs = 0
		}
		players[i] = &cp
	}

	timeLeft := g.EndAt.Sub(now).Milliseconds()
	if timeLeft < 0 {
		timeLeft = 0
	}

	return &typings.TGameSyncPack{
		Props:      boxs,
		Players:    players,
		Bubbles:    g.Bubbles,
		Items:      g.Items,
		TimeLeftMs: timeLeft,
	}
}

func (g *Game) getPlayerByName(name string) *typings.TGamePlayer {
	for _, v := range g.Players {
		if v.Name == name {
			return v
		}
	}
	return nil
}

// ── 工具 ──────────────────────────────────────────────────────

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func isValidMoveTarget(t string) bool {
	switch t {
	case typings.TGamePlayerMoveTarget_Left,
		typings.TGamePlayerMoveTarget_Right,
		typings.TGamePlayerMoveTarget_Up,
		typings.TGamePlayerMoveTarget_Down,
		typings.TGamePlayerMoveTarget_None:
		return true
	}
	return false
}

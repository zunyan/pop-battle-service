package room

import (
	"errors"
	"fmt"
	"pop-battle-service/pkg/game"
	"pop-battle-service/pkg/store"
	"pop-battle-service/pkg/typings"

	socketio "github.com/googollee/go-socket.io"
)

func LinkRouter(server *socketio.Server) {
	// 加入
	server.OnConnect("/room", func(s socketio.Conn) error {
		url := s.URL()
		urlQuery := url.Query()
		roomId := urlQuery.Get("roomId")
		username := urlQuery.Get("username")

		room, err := store.JoinRoom(roomId, username)
		if err != nil {
			s.Leave(roomId)
			s.Close()
			return err
		}

		s.Join(roomId)
		server.BroadcastToRoom("/room", roomId, "message", username+"进入了房间 "+room.Name)
		fmt.Println(username, "加入房间，当前房间人数", len(room.Players))
		server.BroadcastToRoom("/room", roomId, "sync", store.RoomListMap[roomId])
		return nil
	})

	// 选择角色
	server.OnEvent("/room", "choosePlayer", func(s socketio.Conn, role string) error {
		url := s.URL()
		urlQuery := url.Query()
		roomId := urlQuery.Get("roomId")
		username := urlQuery.Get("username")
		fmt.Println(username, "更换角色")
		player := store.FindPlayerInRoom(store.RoomListMap[roomId], username)
		if player == nil {
			return errors.New("无效的用户")
		}
		player.Role = role
		server.BroadcastToRoom("/room", roomId, "sync", store.RoomListMap[roomId])
		return nil
	})

	// 准备
	server.OnEvent("/room", "ready", func(s socketio.Conn) error {
		url := s.URL()
		urlQuery := url.Query()
		roomId := urlQuery.Get("roomId")
		username := urlQuery.Get("username")

		player := store.FindPlayerInRoom(store.RoomListMap[roomId], username)
		if player == nil {
			return errors.New("无效的用户")
		}

		if player.Status == typings.PLAYER_STATUS_READY {
			player.Status = typings.PLAYER_STATUS_PENDING
		} else {
			player.Status = typings.PLAYER_STATUS_READY
		}
		server.BroadcastToRoom("/room", roomId, "sync", store.RoomListMap[roomId])
		return nil
	})

	// 开始对局：至少 2 人，且非房主玩家全部准备完毕。
	// 注意：go-socket.io 的 error ack 到浏览器客户端只剩空对象，失败原因必须走 startFailed 事件显式通知。
	server.OnEvent("/room", "start", func(s socketio.Conn) error {
		url := s.URL()
		urlQuery := url.Query()
		roomId := urlQuery.Get("roomId")
		if !store.HasRoom(roomId) {
			s.Emit("startFailed", "房间不存在")
			return errors.New("房间不存在")
		}

		room := store.RoomListMap[roomId]
		if room.Status == typings.ROOM_STATUS_IN_GAME {
			s.Emit("startFailed", "对局已在进行中")
			return errors.New("对局已在进行中")
		}
		if len(room.Players) < 2 {
			s.Emit("startFailed", "人数不足无法开始")
			return errors.New("人数不足无法开始")
		}
		for _, p := range room.Players {
			if !p.IsMaster && p.Status != typings.PLAYER_STATUS_READY {
				s.Emit("startFailed", "还有玩家未准备")
				return errors.New("还有玩家未准备")
			}
		}

		fmt.Println("开始游戏", room.Name)
		room.Status = typings.ROOM_STATUS_IN_GAME
		game.CreateGame(room)
		server.BroadcastToRoom("/room", roomId, "gameStart", room)
		return nil
	})

	server.OnDisconnect("/room", func(s socketio.Conn, reason string) {
		url := s.URL()
		urlQuery := url.Query()
		roomId := urlQuery.Get("roomId")
		username := urlQuery.Get("username")
		room, exist := store.RoomListMap[roomId]
		if !exist {
			return
		}

		roomName := room.Name
		s.Leave(roomId)

		// 对局进行中（IN_GAME）客户端会关闭房间 socket 进入 /game，属于正常流程；
		// 此时不清理成员/不解散房间，等对局结束玩家返回房间时经 JoinRoom 重逢。
		if room.Status == typings.ROOM_STATUS_IN_GAME {
			return
		}

		server.BroadcastToRoom("/room", roomId, "message", username+"离开了房间"+roomName)
		fmt.Println(username + "离开了房间" + roomName)
		newPlayers := []*typings.Player{}
		var leavePlayer *typings.Player
		for _, v := range room.Players {
			if v.Name != username {
				newPlayers = append(newPlayers, v)
			} else {
				leavePlayer = v
			}
		}

		room.Players = newPlayers

		if len(room.Players) == 0 {
			fmt.Println(roomName, "房间人数不足，自动解散")
			// clear room
			newRooms := []*typings.Room{}
			for _, v := range store.RoomList {
				if v != room {
					newRooms = append(newRooms, v)
				}
			}
			store.RoomList = newRooms
			delete(store.RoomListMap, roomId)

			return
		}

		if leavePlayer != nil && leavePlayer.IsMaster {
			// 房主离开，自动票选下一个人作为房主
			room.Players[0].IsMaster = true
		}

		server.BroadcastToRoom("/room", roomId, "sync", store.RoomListMap[roomId])
	})
}

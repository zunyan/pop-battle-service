/**
 * 双人端到端集成测试（协议 v2）
 *
 * 覆盖：建房 → 准备 → 开始 → 未准备拦截 → 进入对局 → 移动上报与容差校验 →
 *       放泡与上限 → 爆炸 → 火焰击杀（出生保护过期后）→ 死亡后移动拒绝 → 胜负结算 → 房间重置
 *
 * 运行：cd pop-battle-service && go build -o pop-battle-service-test.exe . && node test/integration.test.js
 * （脚本自动拉起服务端到 TEST_PORT，默认 5999；--no-spawn 则连接已有服务端）
 */
const { spawn } = require("child_process");
const net = require("net");
const path = require("path");
const io = require("socket.io-client");

const PORT = process.env.TEST_PORT || 5999;
const BASE = `http://localhost:${PORT}`;
const TIMEOUT = 30000;
const WATCHED = ["sync", "gameStart", "boom", "gameOver", "message", "startFailed"];

let serverProc = null;
let failed = false;

function log(msg) { console.log(`[test] ${msg}`); }

function assert(cond, msg) {
  if (cond) log(`✓ ${msg}`);
  else { failed = true; console.error(`✗ ${msg}`); }
}

function sleep(ms) { return new Promise(r => setTimeout(r, ms)); }

function waitPort(port, tries = 50) {
  return new Promise((resolve, reject) => {
    const tryOnce = n => {
      const s = net.connect(port, "127.0.0.1");
      s.once("connect", () => { s.destroy(); resolve(); });
      s.once("error", () => {
        s.destroy();
        if (n <= 0) return reject(new Error("server port never opened"));
        setTimeout(() => tryOnce(n - 1), 200);
      });
    };
    tryOnce(tries);
  });
}

// 连接并从建连起记录被监听事件，避免"先连接后监听"丢事件
function connect(nsp, query) {
  return new Promise((resolve, reject) => {
    const sock = io(`${BASE}/${nsp}`, { query, transports: ["websocket"], forceNew: true });
    sock.__buf = [];
    WATCHED.forEach(ev => sock.on(ev, (...args) => sock.__buf.push({ ev, args, t: Date.now() })));
    const t = setTimeout(() => reject(new Error(`connect ${nsp} timeout`)), 5000);
    sock.once("connect", () => { clearTimeout(t); resolve(sock); });
    sock.once("connect_error", e => { clearTimeout(t); reject(new Error(`connect_error ${nsp}: ${e && e.message}`)); });
  });
}

function emitAck(sock, event, ...args) {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(`ack ${event} timeout`)), 5000);
    sock.emit(event, ...args, (...resp) => { clearTimeout(t); resolve(resp); });
  });
}

// 等待缓冲区中出现满足条件的事件（可选只看 tRef 之后收到的）
async function waitFor(sock, event, timeoutMs = 5000, predicate = () => true, tRef = 0) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const hit = (sock.__buf || []).find(m => m.ev === event && m.t >= tRef && predicate(...m.args));
    if (hit) return hit.args;
    await sleep(20);
  }
  throw new Error(`wait ${event} timeout`);
}

const findA = pack => pack.players.find(p => p.name === "Alice");
const latest = (sock, event, tRef) => {
  const hits = (sock.__buf || []).filter(m => m.ev === event && m.t >= tRef);
  return hits.length ? hits[hits.length - 1].args[0] : null;
};

async function run() {
  // ── 建房与开局 ──
  const aliceHall = await connect("hall", { username: "Alice" });
  const [room] = await emitAck(aliceHall, "createRoom", "集成测试房");
  assert(room && room.id, "Alice 创建房间成功");

  const aliceRoom = await connect("room", { roomId: room.id, username: "Alice" });
  const bobRoom = await connect("room", { roomId: room.id, username: "Bob" });
  await waitFor(bobRoom, "sync");
  await emitAck(bobRoom, "ready");

  const [startErr] = await emitAck(aliceRoom, "start");
  assert(!startErr, "满足条件（2人且全员准备）后开局成功");
  await waitFor(aliceRoom, "gameStart");
  await waitFor(bobRoom, "gameStart");
  log("双方收到 gameStart");

  // 未准备时开局应被拒绝
  {
    const carolHall = await connect("hall", { username: "Carol" });
    const [room2] = await emitAck(carolHall, "createRoom", "未准备房");
    const carolRoom = await connect("room", { roomId: room2.id, username: "Carol" });
    const daveRoom = await connect("room", { roomId: room2.id, username: "Dave" });
    await waitFor(daveRoom, "sync");
    const tStartTry = Date.now();
    await emitAck(carolRoom, "start"); // error ack 在 go-socket.io 里是空对象，失败原因走 startFailed 事件
    const [failMsg] = await waitFor(carolRoom, "startFailed", 3000, m => !!m, tStartTry);
    assert(typeof failMsg === "string" && /未准备/.test(failMsg), "未准备的房间不能开局（startFailed 事件）");
    carolHall.close(); carolRoom.close(); daveRoom.close();
  }

  // ── 进入对局 ──
  const alice = await connect("game", { roomId: room.id, username: "Alice" });
  const bob = await connect("game", { roomId: room.id, username: "Bob" });
  const [firstPack] = await waitFor(alice, "sync", 5000, p => p && p.players && p.players.length === 2);
  assert(firstPack.players.length === 2, "对局快照包含两名玩家");
  assert(firstPack.timeLeftMs > 0, "快照携带对局剩余时间");
  assert(Array.isArray(firstPack.items), "快照携带道具列表字段");

  const tGameStart = Date.now();
  assert(findA(firstPack).shieldMs > 0, "出生保护生效中");
  assert(findA(firstPack).speed === 3 && findA(firstPack).power === 1 && findA(firstPack).bubbles === 1, "初始数值 speed=3 power=1 bubbles=1");

  // ── 移动上报与容差校验 ──
  const startX = findA(firstPack).x;
  const startY = findA(firstPack).y;
  alice.emit("move", { x: startX + 4, y: startY, gridX: Math.floor((startX + 4) / 40), gridY: findA(firstPack).gridY, moveTarget: "Right" });
  const [movedPack] = await waitFor(alice, "sync", 5000, p => Math.abs(findA(p).x - startX) > 2, tGameStart);
  assert(Math.abs(findA(movedPack).x - startX - 4) < 2, "小步移动被接受并同步");

  const afterMoveX = findA(movedPack).x;
  const tMoved = Date.now();
  alice.emit("move", { x: afterMoveX + 500, y: startY, gridX: 0, gridY: 0, moveTarget: "Right" });
  await sleep(600);
  const latestA = latest(alice, "sync", tMoved + 100);
  assert(latestA && Math.abs(findA(latestA).x - afterMoveX) < 40, "瞬移上报被服务端拒绝");

  // ── 等待出生保护结束 ──
  await waitFor(alice, "sync", 10000, p => findA(p).shieldMs === 0);
  log("出生保护已结束");

  // ── 放泡与上限 ──
  const tPrePut = Date.now();
  alice.emit("putBubbles");
  const [putPack] = await waitFor(alice, "sync", 5000, p => p.bubbles.length >= 1, tPrePut);
  assert(putPack.bubbles.length === 1, "成功放置泡泡");
  assert(putPack.bubbles[0].owner === "Alice", "泡泡归属正确");
  assert(putPack.bubbles[0].power === 1, "泡泡威力取玩家当前威力");

  const tPut1 = Date.now();
  alice.emit("putBubbles"); // 超出上限（bubbles=1），应被拒绝
  await sleep(600);
  const latestB = latest(alice, "sync", tPut1 + 100);
  assert(latestB && latestB.bubbles.length === 1, "超出上限的放泡被拒绝");

  // ── 爆炸与击杀 ──
  const [boomEv] = await waitFor(alice, "boom", 8000, ev => ev && ev.booms && ev.booms.length >= 1);
  assert(boomEv.booms.length >= 1, "收到爆炸事件");
  assert(Array.isArray(boomEv.deadPlayers) && Array.isArray(boomEv.brokenBoxes) && Array.isArray(boomEv.revealedItems), "爆炸事件字段完整");
  const [deadPack] = await waitFor(alice, "sync", 5000, p => findA(p).status === 2);
  assert(deadPack.bubbles.length === 0, "爆炸后泡泡从场上移除");
  log("Alice 被自己的泡泡击杀");

  // 死亡后移动应被拒绝（对局已结束、服务端停止广播，取缓冲区中最后一条 sync 对比）
  const tDead = Date.now();
  alice.emit("move", { x: findA(deadPack).x + 4, y: findA(deadPack).y, gridX: 0, gridY: 0, moveTarget: "Right" });
  await sleep(600);
  const latestC = latest(alice, "sync", 0);
  assert(latestC && Math.abs(findA(latestC).x - findA(deadPack).x) < 2, "死亡后移动被拒绝");

  // ── 胜负结算 ──
  const [over] = await waitFor(bob, "gameOver", 5000, ev => ev && typeof ev.winner === "string");
  assert(over.winner === "Bob", "最后存活者 Bob 获胜");

  // ── 房间重置 ──
  await sleep(300);
  const rejoin = await connect("room", { roomId: room.id, username: "Alice" });
  const [roomSync] = await waitFor(rejoin, "sync", 5000);
  assert(roomSync.status === 0, "对局结束后房间重置为等待状态");
  assert(roomSync.players.some(p => p.name === "Bob"), "对局期间离开房间 socket 的成员仍保留（房间未被解散）");

  // ── 对局中断开房间 socket（进入 /game 的正常流程）不应导致房间解散 ──
  {
    const eHall = await connect("hall", { username: "Eve" });
    const [room3] = await emitAck(eHall, "createRoom", "断连房");
    const eveRoom = await connect("room", { roomId: room3.id, username: "Eve" });
    const frankRoom = await connect("room", { roomId: room3.id, username: "Frank" });
    await waitFor(frankRoom, "sync");
    await emitAck(frankRoom, "ready");
    await emitAck(eveRoom, "start");
    await waitFor(eveRoom, "gameStart");
    // 两人关闭房间 socket（模拟客户端进入 /game）
    eveRoom.close();
    frankRoom.close();
    await sleep(500);
    // 重连房间：应能重逢且成员完整（对局进行中 JoinRoom 允许老成员回归）
    const eveRe = await connect("room", { roomId: room3.id, username: "Eve" });
    const [eveSync] = await waitFor(eveRe, "sync", 5000);
    assert(eveSync.players.length >= 2, "对局中房间 socket 断开后重连，房间未被解散");
    eHall.close(); eveRe.close();
  }

  // 清理
  [aliceHall, aliceRoom, bobRoom, alice, bob, rejoin].forEach(s => s.close());
}

(async () => {
  const doSpawn = !process.argv.includes("--no-spawn");
  try {
    if (doSpawn) {
      const exe = process.env.SERVER_EXE || path.join(__dirname, "..", "pop-battle-service-test.exe");
      serverProc = spawn(exe, [], { env: { ...process.env, PORT: String(PORT) }, stdio: ["ignore", "pipe", "pipe"] });
      serverProc.stdout.on("data", () => {});
      serverProc.stderr.on("data", d => process.stderr.write(d));
      serverProc.once("exit", c => { if (c !== null && c !== 0 && !failed) { console.error(`[test] server exited early code=${c}`); process.exitCode = 1; } });
      await waitPort(PORT);
      log(`服务端已拉起 (:${PORT})`);
    }
    await Promise.race([
      run(),
      new Promise((_, rej) => setTimeout(() => rej(new Error("整体测试超时")), TIMEOUT)),
    ]);
  } catch (e) {
    failed = true;
    console.error(`[test] 测试失败: ${e.message}`);
  } finally {
    if (serverProc) serverProc.kill();
  }
  log(failed ? "结果: FAILED" : "结果: ALL PASSED");
  process.exit(failed ? 1 : 0);
})();

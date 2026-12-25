package scenario

// builtinDocuments holds the built-in Vanilla parity scenarios as YAML
// documents. They go through the same parser as a user supplied file, so a
// builtin can never drift away from the scenario language the CLI accepts.
var builtinDocuments = map[string]string{
	"movement-zero-pullback": `name: movement-zero-pullback
description: Walk, sprint and jump on flat ground and assert that neither server ever pulls the client back.
setupCommands:
  - gamerule doDaylightCycle false
  - gamerule doMobSpawning false
  - time set 6000
  - weather clear
  - fill 0 63 0 16 63 24 minecraft:stone
  - tp @p 0 64 0 0 0
steps:
  - type: server_command
    name: freeze the tick loop
    command: tick freeze
  - type: bot_action
    name: walk north
    action: move
    position: [0, 64, 8]
  - type: bot_action
    name: sprint east
    action: sprint
    position: [8, 64, 8]
  - type: tick_step
    ticks: 20
  - type: bot_action
    name: jump north
    action: jump
    position: [8, 64, 16]
  - type: tick_step
    ticks: 40
  - type: wait_for
    name: the client tick reaches 40
    condition: ticks >= 40
    timeoutMs: 4000
    pollIntervalMs: 50
  - type: wait_for
    name: the player stands where the walk ended
    condition: entity @player within 0.5 of 8,64,16
    timeoutMs: 4000
    pollIntervalMs: 50
assertions:
  - condition: pullbacks == 0
    description: The server never corrected the predicted client position.
  - condition: entity @player within 0.5 of 8,64,16
    description: The player finished on the expected block.
  - condition: packet C2S move_player >= 3
    description: Every movement produced a client to server move packet.
tolerance:
  position: 0.1
  pullbacks: 0
  packets: 0`,
	"block-place-break": `name: block-place-break
description: Place and break one stone block and assert both servers converge on the same block state.
setupCommands:
  - gamerule doDaylightCycle false
  - fill 0 63 0 2 66 2 minecraft:air
  - setblock 1 63 1 minecraft:grass_block
  - tp @p 1 64 1 0 0
steps:
  - type: server_command
    command: tick freeze
  - type: bot_action
    name: pick the stone stack
    action: select_slot
    slot: 0
    item: minecraft:stone
  - type: bot_action
    name: place stone
    action: place_block
    position: [0, 64, 0]
    block: minecraft:stone
  - type: wait_for
    name: the placed block shows up
    condition: block 0,64,0 is minecraft:stone
    timeoutMs: 4000
    pollIntervalMs: 50
  - type: tick_step
    ticks: 5
  - type: bot_action
    name: break the placed block
    action: break_block
    position: [0, 64, 0]
  - type: wait_for
    name: the block is gone again
    condition: block 0,64,0 is minecraft:air
    timeoutMs: 4000
    pollIntervalMs: 50
assertions:
  - condition: block 0,64,0 is minecraft:air
    description: The placed block was removed by the break action.
  - condition: block 1,63,1 is minecraft:grass_block
    description: The floor under the player stayed untouched.
  - condition: pullbacks == 0
    description: Placing and breaking a block never moved the client.
tolerance:
  position: 0.1`,
	"redstone-piston-pulse": `name: redstone-piston-pulse
description: Pulse a piston with a redstone block and compare the extended head of both servers.
setupCommands:
  - gamerule doDaylightCycle false
  - fill 0 63 0 4 66 4 minecraft:air
  - setblock 1 64 0 minecraft:piston[facing=east]
  - setblock 2 64 0 minecraft:air
  - tp @p 0 64 3 0 0
steps:
  - type: server_command
    command: tick freeze
  - type: bot_action
    name: power the piston
    action: place_block
    position: [0, 64, 0]
    block: minecraft:redstone_block
  - type: tick_step
    ticks: 3
  - type: wait_for
    name: the piston head extends
    condition: block 2,64,0 is minecraft:piston_head
    timeoutMs: 4000
    pollIntervalMs: 50
  - type: bot_action
    name: cut the power
    action: break_block
    position: [0, 64, 0]
  - type: tick_step
    ticks: 3
  - type: wait_for
    name: the piston head retracts
    condition: block 2,64,0 is minecraft:air
    timeoutMs: 4000
    pollIntervalMs: 50
assertions:
  - condition: block 1,64,0 is minecraft:piston[facing=east]
    description: The piston itself stayed in place.
  - condition: block 0,64,0 is minecraft:air
    description: The redstone block was removed again.
  - condition: pullbacks == 0
    description: The piston pulse never moved the client.
tolerance:
  position: 0.1`,
	"fluid-water-flow": `name: fluid-water-flow
description: Let one water source flow and compare how far both servers spread it.
setupCommands:
  - gamerule doDaylightCycle false
  - fill 0 63 0 6 66 6 minecraft:air
  - setblock 0 63 0 minecraft:stone
  - tp @p 3 64 3 0 0
steps:
  - type: server_command
    command: tick freeze
  - type: bot_action
    name: place the water source
    action: place_block
    position: [0, 64, 0]
    block: minecraft:water
  - type: tick_step
    ticks: 20
  - type: wait_for
    name: water reached three blocks
    condition: block 3,64,0 is minecraft:water
    timeoutMs: 5000
    pollIntervalMs: 100
  - type: wait_for
    name: water reached four blocks
    condition: block 4,64,0 is minecraft:water
    timeoutMs: 5000
    pollIntervalMs: 100
assertions:
  - condition: block 3,64,0 is minecraft:water
    description: The flow reached three blocks from the source.
  - condition: block 6,64,0 is minecraft:air
    description: The flow stopped inside the seven block range.
  - condition: packet S2C block_update >= 2
    description: Both fluid ticks reached the client.
tolerance:
  position: 0.1`,
	"inventory-container-sync": `name: inventory-container-sync
description: Move a stack between the player inventory and a chest and compare the container sync.
setupCommands:
  - gamerule doDaylightCycle false
  - setblock 1 64 0 minecraft:chest
  - tp @p 0 64 0 0 0
steps:
  - type: server_command
    command: tick freeze
  - type: bot_action
    name: pick the diamond stack
    action: select_slot
    slot: 0
    item: minecraft:diamond
  - type: bot_action
    name: open the chest
    action: interact
    position: [1, 64, 0]
    target: chest
  - type: bot_action
    name: store sixteen diamonds
    action: move_item
    slot: 0
    target: container
    count: 16
  - type: tick_step
    ticks: 2
  - type: wait_for
    name: the click reached the server
    condition: packet C2S click_window >= 1
    timeoutMs: 4000
    pollIntervalMs: 50
assertions:
  - condition: block 1,64,0 is minecraft:chest
    description: The chest is still there after the transfer.
  - condition: packet S2C set_slot >= 1
    description: The server echoed the container slots back to the client.
  - condition: pullbacks == 0
    description: Opening a container never pulled the client back.
tolerance:
  position: 0.1
  packets: 1`,
}

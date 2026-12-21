// Package pace coordinates tiered HTTP 429 pacing, shared upstream channel/pool
// cooldowns, and half-open single-probe recovery across concurrent model workers.
//
// It is the model-side home of the upstream model pool's shared 429 coordination:
// the Coordinator is a self-contained, clock/random-injectable application rule
// book consumed by assistant/models, so models never depends on the chat-channel
// orchestration package assistant/channelpace.
//
//persona:layer application
package pace

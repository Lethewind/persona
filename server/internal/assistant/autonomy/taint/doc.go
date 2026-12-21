// Package taint keeps which assistant turns run third-party content (external data), so that the autonomy gate asks
// the owner before their outward writes: a mark per message that brings such content into a conversation, waiting in
// the conversation's line for the turn that runs it, and the marks an external_data tool's return sets on the turn
// running it. autonomy.Engine embeds a Tracker.
//
//persona:layer application
package taint

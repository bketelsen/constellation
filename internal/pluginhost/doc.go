// Package pluginhost starts the plugins that the user approved and speaks the
// plugin protocol (schema/plugin.schema.json) with them over stdio. What a plugin
// registers goes to the Hub's extension registry (internal/extension).
//
// A plugin runs as the Hub's user and is not sandboxed. The limits here keep a
// broken plugin from stopping the Hub, not a hostile one from harming it.
//
// See docs/design/plugin-host.md.
package pluginhost

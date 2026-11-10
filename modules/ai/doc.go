// Package ai is the optional assistant: a chat docked beside every screen,
// backed by local models through llama.cpp or by a provider the admin connects
// (any OpenAI-compatible API, Anthropic or Google Gemini). Its tools are
// generated from the API with the signed-in user's permissions, and every
// change it proposes is a change set the user reviews. It also serves the API
// to outside assistant apps over MCP and runs diagnostics.
//
// Its screens live in ui/src/modules/ai and its documentation in
// docs/site/src/content/docs/modules/ai.md.
//
// Two evaluation suites keep it honest. The scripted one, eval_test.go,
// holds the assistant to what any model must be kept to, whatever it asks
// for, and runs with every other test. The live one, eval_live_test.go,
// asks a real model the questions a model of its size must answer well;
// make ai-eval runs it against a model's OpenAI-compatible API.
package ai

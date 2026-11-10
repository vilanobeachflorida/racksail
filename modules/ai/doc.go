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
// Evaluation suites keep it honest. The scripted ones run with every other
// test, and on their own with make ai-eval, as every release runs them:
// eval_test.go holds the assistant to what any model must be kept to,
// whatever it asks for, and eval_sizes_test.go scripts what models of each
// size tend to do, such as cutting a tool's arguments short. The live one,
// eval_live_test.go, asks a real model the questions a model of its size
// must answer well; make ai-eval-live runs it against a model's
// OpenAI-compatible API.
package ai

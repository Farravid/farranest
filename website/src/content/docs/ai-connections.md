---
title: Connect a model
description: Connect a local model, an OpenAI-compatible server, the Anthropic API or your own Claude Code binary, and what each one receives.
---

Add connections under *Settings → AI*. Each has a name, and the default one is used unless an agent is set to another. **Test** makes one short call: it checks that the model answers and that it can call tools. It does not measure how well the model decides; for that, see [Test your model](../local-ai/#test-your-model).

## What a connection can be

| Provider | Needs | Notes |
|---|---|---|
| **OpenAI-compatible** | Base URL, model, optional key | Ollama, llama.cpp, vLLM, LocalAI, OpenRouter and anything that speaks the OpenAI chat API. A server at home keeps your logs at home. |
| **Anthropic (API)** | Model and your API key | Leave the base URL empty to use Anthropic's API. The key is stored encrypted. |
| **Claude Code** | The `claude` binary on the server and a token | Uses your Claude subscription. See below. |

If your server asks for a user and a password, write them in the base URL, as in `http://sam:password@ai.example.com/v1`. Farranest never shows that password again: `‹hidden›` appears in its place. If you save the connection with `‹hidden›` there, it keeps the saved password, but only for the same server. If you change the server, write the password again. A user without a password, as in `http://token@ai.example.com/v1`, may be a token, so it is hidden in the same way.

The model must support tool calling (Qwen, Llama 3.1 or later, Mistral and similar). With Ollama, raise `num_ctx` to 8192 or more so tools and logs fit.

Models that reason before they answer work too, if the server sends the reasoning apart from the answer. Farranest leaves them 4,000 tokens to reason on top of the limit of each answer. A server that refuses such a large limit gets the smaller one.

How much each agent reasons is on its page (see [When an agent works and how much it reasons](../ai-agents/#when-an-agent-works-and-how-much-it-reasons)). Farranest sends the level as `reasoning_effort` to an OpenAI-compatible server and as `output_config.effort` to Anthropic, where *A lot* also turns on adaptive thinking, because some models do not reason without it. A server that refuses one of these fields, or the temperature, is asked again without it.

If you have not set one up and Farranest finds Ollama or llama.cpp on your network, it saves the connection but leaves it **off** and asks you under *Overview › Waiting for you*. Until a person with a session approves it, it receives nothing. API keys and the autopilot cannot approve it. If you reject it or delete that connection, Farranest does not ask again.

## Claude Code: bring your own binary

Farranest does not ship Claude Code. It is Anthropic's software under its own license, which does not allow redistribution. If you want to use your subscription through it:

1. Install Claude Code on the server yourself and accept its terms. See [Anthropic's legal page](https://code.claude.com/docs/en/legal-and-compliance).
2. If `claude` is not in the hub's `PATH`, point `FARRANEST_CLAUDE_BIN` at it. In the container image the binary has to be mounted in, since the image does not include it.
3. Run `claude setup-token` on a computer where you are signed in and paste the token into the connection under *Settings → AI*.

Farranest then starts the binary for each answer, with telemetry, auto-update, memory and project files disabled. The connection goes to `api.anthropic.com`, so air-gapped mode cuts it.

## What data leaves your network

With a model at home, nothing. With a hosted model (Anthropic, OpenRouter or Claude Code), Farranest sends the question, the output of the tools it called (service names, metrics, log lines, release notes) and the instructions. Secret values in compose files are masked before they go to the model. If you add [outside tools](../ai-outside-tools/), their servers receive what the agents ask them, also with a model at home. *Settings → Outgoing connections* lists every destination. Air-gapped mode cuts hosted models but not one on your own network.

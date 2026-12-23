# AI providers

Edition uses three AI roles:

| Role | Used for | Request |
| --- | --- | --- |
| Embeddings | Article vectors, story candidates, ranking, coverage | `POST {base}/embeddings` |
| Decisions | Same-story and topic checks, checking comparisons | `POST {base}/systemone` (`noul` questions) |
| Text generation | Story overviews, edition briefs, topic naming, comparing sources | `POST {base}/responses`, JSON in the reply |

Roles that use the `openai` provider send decisions and text generation to `POST {base}/chat/completions` instead, which almost every AI service and local server supports.

By default all three use LunaRoute with `LUNAROUTE_BASE_URL` and `LUNAROUTE_API_KEY`. Nothing changes for existing installs. Leave every AI setting empty to run feed-only.

Each role can choose its provider separately:

| Variable | Values | Default |
| --- | --- | --- |
| `EDITION_<ROLE>_PROVIDER` | `lunaroute`, `ollama`, `openai` | `lunaroute` |
| `EDITION_<ROLE>_BASE_URL` | URL ending in `/v1` | LunaRoute: `LUNAROUTE_BASE_URL`. Ollama: `http://localhost:11434/v1`. OpenAI-compatible: none, required |
| `EDITION_<ROLE>_API_KEY` | key | LunaRoute: `LUNAROUTE_API_KEY`. Ollama: `OLLAMA_API_KEY` for `https://` endpoints only. OpenAI-compatible: none, optional |
| `EDITION_<ROLE>_MODEL` | model name | Required for Ollama and OpenAI-compatible roles |

`<ROLE>` is `EMBED`, `DECIDER`, or `LLM`. AI jobs run only when every role is ready. A LunaRoute role needs a key. An Ollama role needs a model, plus a key when it points at `ollama.com`. An `openai` role needs a base URL and a model.

`OLLAMA_API_KEY` is only sent to Ollama endpoints with an `https://` URL, so a cloud key is never sent over plaintext HTTP to a local Ollama server. For a plaintext endpoint that needs a key, set `EDITION_<ROLE>_API_KEY` explicitly.

## Example: local embeddings, hosted decisions and briefs

```bash
# Embeddings on this machine
ollama pull embeddinggemma-2:270m
EDITION_EMBED_PROVIDER=ollama
EDITION_EMBED_MODEL=embeddinggemma-2:270m
# In Docker Compose, reach the host's Ollama:
EDITION_EMBED_BASE_URL=http://host.docker.internal:11434/v1

# Decisions and generation on Ollama's cloud
OLLAMA_API_KEY=...            # from ollama.com/settings/keys
EDITION_DECIDER_PROVIDER=ollama
EDITION_DECIDER_BASE_URL=https://ollama.com/v1
EDITION_DECIDER_MODEL=clef
EDITION_LLM_PROVIDER=ollama
EDITION_LLM_BASE_URL=https://ollama.com/v1
EDITION_LLM_MODEL=glm-5.3-flash
```

Any role can stay on LunaRoute. For example, set only the `EMBED` variables to keep vectors local while LunaRoute handles the rest.

Ollama listens on `127.0.0.1:11434` by default. Docker Desktop forwards `host.docker.internal` to it. On Linux, `compose.yaml` maps `host.docker.internal` to the host gateway, and Ollama must also listen on the Docker bridge (`OLLAMA_HOST=172.17.0.1`). Do not bind Ollama to `0.0.0.0` on an untrusted network; it has no authentication.

Hosted models through a local Ollama (for example `clef:cloud` at `http://localhost:11434/v1`) also work once you run `ollama signin`. Clef in Ollama's cloud needs Ollama 0.40.6 or later.

## Example: any OpenAI-compatible service

Use `openai` for OpenRouter, OpenAI, Mistral, LM Studio, llama.cpp, vLLM, and other services that offer `/chat/completions` and `/embeddings`:

```bash
# Hosted
EDITION_LLM_PROVIDER=openai
EDITION_LLM_BASE_URL=https://openrouter.ai/api/v1
EDITION_LLM_API_KEY=...
EDITION_LLM_MODEL=mistralai/mistral-5-flash

# On another machine in your network, with no key
EDITION_DECIDER_PROVIDER=openai
EDITION_DECIDER_BASE_URL=http://192.168.1.50:1234/v1
EDITION_DECIDER_MODEL=qwen3.5-9b
```

The API key is optional because most local servers need none. Edition never sends `LUNAROUTE_API_KEY` or `OLLAMA_API_KEY` to an `openai` endpoint, so a hosted service needs `EDITION_<ROLE>_API_KEY`.

Two limits: the base URL cannot contain a query string, so Azure's older `?api-version=` addresses do not work, and the model's chat template must accept a system message, which Gemma 2's default template does not.

### Choosing a model for decisions

A System One model such as Jev or Clef is trained to return probabilities, and it is the better choice for decisions when you can use one. A chat model is asked to estimate the same probabilities, so results depend heavily on the model.

In a small comparison on real articles, with Jev as the reference and Edition's default thresholds:

| Model | Same-story questions that agreed | Topic questions that agreed |
| --- | --- | --- |
| `mistralai/mistral-5-flash` | 90% of 83 | 96.5% of 200 |
| `qwen/qwen3.5-9b` | 62% of 39 | 93% of 130 |

Agreement is not accuracy, and the samples are small. The 9B model mostly erred by joining articles that only shared a subject. Mistral took about 4 seconds per request, against 0.1 seconds for Jev. After switching, look through your story clusters and raise `EDITION_STORY_DECIDE_THRESHOLD` if unrelated articles are grouped.

## Comparing sources

**Compare facts** on a story asks the text generation model what its sources agree and disagree on. It runs only when you select it, never in the background.

| Part | Requests |
| --- | --- |
| Comparison | 1 to the text generation model |
| Check of "only one reports" claims | 0 to 8 to the decision model: one for each compared source that could also make a claim, and none when there are no such claims |

A story with 3 independent sources typically needs 4 requests. Turn the check off under **Settings -> AI** to always use 1; the "Only one reports" section is then hidden.

One comparison sends up to 32,000 characters of article text, roughly 8,000 tokens, from at most 8 sources. If your model has a smaller context window, lower **Comparison text limit** under **Settings -> AI**. When a provider rejects the input as too long, Edition retries once with half the text.

Ollama cuts input that does not fit without reporting an error. Edition notices when the reported token count is far too low, stores nothing, and says that the context window is too small. To use comparisons with a local Ollama, start it with `OLLAMA_CONTEXT_LENGTH=16384` or more. A server that reports no token counts gives Edition no way to notice.

## Privacy boundary

- A local embeddings server keeps article text on your machine.
- Decisions send article titles and excerpts to the decision provider. Text generation sends titles, excerpts, and cluster context to the generation provider. **Compare facts** can send more of each article than a summary does: up to 4,000 characters from each source to the generation provider, and the same text to the decision provider when it checks claims. With a hosted provider, that text leaves your machine.
- Edition does not log API keys or full request text. Error messages include the endpoint URL, the HTTP status, and at most 200 characters of the provider's error body. Usage-limit errors omit the body because providers put the account name in it.

## Vector spaces

Vectors are stored under the embedding model's name. With the Ollama provider the stored name is `ollama/<model>` (for example `ollama/embeddinggemma-2:270m`), so vectors from different providers or models never mix. The `openai` provider stores the model name exactly as you set it, like LunaRoute, so moving a role between those two with the same model keeps its vectors. Do not point an existing name at a different model, because the old and new vectors would then mix. Switching models starts a new vector space. The background backfill (`EDITION_EMBED_BACKFILL`) or `edition embed-backfill` fills it. Old vectors stay in the database.

A new embedding model changes similarity scores. `EDITION_STORY_SIM_THRESHOLD` only selects candidates for the decision model, but check clusters after switching, and use `edition cluster-eval` to compare models before relying on the LunaRoute thresholds.

## Rate limits and failures

- HTTP 429, 502, 503, and 504 are retried up to five attempts with jittered backoff. A `Retry-After` up to 60 seconds is honoured; a longer one fails the call at once.
- A 429 that reports a usage limit or quota is not retried.
- 401 and 403 are reported as access denied, and 402 as a plan or payment problem. None of them is retried within a request.
- Ollama roles send at most two requests at a time each. LunaRoute roles send up to eight, and so do `openai` roles, except that plain `http://` endpoints get two because they are usually local servers.
- OpenRouter reserves credit for every request in progress, so a nearly empty account can return HTTP 402 before it reaches zero.
- Edition's job queue keeps retrying after provider failures: lost connections, timeouts, HTTP 401, 402, 403, 408, 429, and 5xx, and exhausted quotas. Retries start 30 seconds apart, slow to hourly, and stop 7 days after the job was created. Restarting Edition, for example after replacing a key, retries them right away.
- Other failures, such as invalid model output or an unknown model, are abandoned after 5 attempts. Run `edition retry-jobs` to try them again. If you use automatic retention, do so within 7 days of the failure, before cleanup removes them.
- If you turn AI off during an outage, delayed AI jobs wait until it is configured again.
- Generation keeps its existing validation: empty or invalid JSON is an error, never stored.
- Requests to `/chat/completions` contain only the model and messages, because services disagree about optional settings. A reply cut off at the model's output limit is an error.
- Ollama's cloud does not enforce JSON output, so Edition asks for JSON in the prompt and validates the reply. In testing, `glm-5.3-flash` occasionally answered a topic brief in plain Markdown (2 of 24 calls). Edition retries that brief once, then skips the topic for that edition; the next edition tries again.

## Rollback

Unset the `EDITION_<ROLE>_*` variables (or set the provider to `lunaroute`) and restart. The LunaRoute vectors are still stored, so ranking and clustering resume where they stopped. Articles fetched while another provider was active are embedded by the background backfill.

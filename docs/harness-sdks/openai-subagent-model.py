# Throwaway prototype for IMM-2057: can an OpenAI Agents SDK sub-agent (as_tool) run on a
# different model AND a different provider (base URL + credential) from its parent?
# Run behind record-proxy.mjs with providers A and B.
# Modes:
#   fixed   - parent on provider A, child (as_tool) on provider B with another model.
#   runtime - a custom function tool lets the PARENT model pick the child's provider
#             and model per call; the tool builds the child Agent and runs it.
# Usage: python openai-subagent-model.py <out.jsonl> <fixed|runtime> <portA> <portB>
import asyncio, json, os, sys, tempfile, time, datetime
from openai import AsyncOpenAI
from agents import Agent, Runner, RunHooks, function_tool, OpenAIChatCompletionsModel, set_trace_processors
from agents.tracing import TracingProcessor

OUT, MODE, PORT_A, PORT_B = sys.argv[1:5]
T0 = time.time()
fh = open(OUT, "w")


def log(kind, data):
    fh.write(json.dumps({"t": datetime.datetime.now(datetime.timezone.utc).isoformat(),
                         "ms": int((time.time() - T0) * 1000), "kind": kind, "data": data}, default=str) + "\n")
    fh.flush()


class Spans(TracingProcessor):
    # Local only: replaces the default exporter, so nothing is sent to OpenAI.
    def on_trace_start(self, trace): pass
    def on_trace_end(self, trace): pass
    def on_span_start(self, span): pass
    def on_span_end(self, span):
        d = span.span_data.export()
        if d.get("type") in ("generation", "agent", "function"):
            keep = {k: d.get(k) for k in ("type", "name", "model", "model_config") if d.get(k) is not None}
            log("span_end", {"span_id": span.span_id, "parent_id": span.parent_id, **keep})
    def shutdown(self): pass
    def force_flush(self): pass


set_trace_processors([Spans()])


class Hooks(RunHooks):
    def __init__(self, label): self.label = label
    async def on_llm_start(self, ctx, agent, system_prompt, input_items):
        m = agent.model
        log("hook", {"run": self.label, "event": "llm_start", "agent": agent.name,
                     "model": getattr(m, "model", m), "base_url": str(getattr(getattr(m, "_client", None), "base_url", ""))})
    async def on_tool_start(self, ctx, agent, tool):
        log("hook", {"run": self.label, "event": "tool_start", "agent": agent.name, "tool": tool.name})


work = tempfile.mkdtemp(prefix="work-", dir=os.path.dirname(os.path.abspath(__file__)))
for n in ["a.txt", "b.txt", "c.txt"]:
    open(os.path.join(work, n), "w").write(n)

PROVIDERS = {
    "A": AsyncOpenAI(base_url=f"http://127.0.0.1:{PORT_A}/v1", api_key="dummy-token-A"),
    "B": AsyncOpenAI(base_url=f"http://127.0.0.1:{PORT_B}/v1", api_key="dummy-token-B"),
}
parent_model = OpenAIChatCompletionsModel(model="qwen3.8:27b", openai_client=PROVIDERS["A"])


@function_tool
def list_files(directory: str) -> str:
    """List the entries of a directory, one per line."""
    return "\n".join(sorted(os.listdir(directory)))


def make_counter(provider: str, model: str) -> Agent:
    return Agent(name=f"counter[{provider}/{model}]",
                 model=OpenAIChatCompletionsModel(model=model, openai_client=PROVIDERS[provider]),
                 instructions="You count files. Call list_files on the directory you are given, then reply with just the number of entries.",
                 tools=[list_files])


if MODE == "fixed":
    tools = [make_counter("B", "gpt-oss:20b").as_tool(
        "count_files", "Starts a sub-agent that counts the entries in one directory. Input: the directory path.",
        hooks=Hooks("nested"))]
    prompt = f"How many entries are in the directory {work}? Use count_files."
else:
    @function_tool
    async def spawn_counter(directory: str, provider: str, model: str) -> str:
        """Start a sub-agent that counts the entries in a directory.

        Args:
            directory: the directory to count.
            provider: which provider runs the sub-agent, "A" or "B".
            model: the model id for the sub-agent on that provider.
        """
        log("spawn", {"provider": provider, "model": model})
        if provider not in PROVIDERS:
            return f"unknown provider {provider}"
        res = await Runner.run(make_counter(provider, model), directory, hooks=Hooks("nested"), max_turns=6)
        return str(res.final_output)
    tools = [spawn_counter]
    prompt = (f"Count the entries in {work} by calling spawn_counter once with provider \"B\" and model \"gpt-oss:20b\". "
              "Report the number.")

main = Agent(name="orchestrator", model=parent_model, tools=tools,
             instructions="You never count files yourself. Delegate to the sub-agent tool.")


async def main_():
    log("meta", {"mode": MODE, "prompt": prompt})
    res = await Runner.run(main, prompt, hooks=Hooks("outer"), max_turns=6)
    log("final", str(res.final_output))


asyncio.run(asyncio.wait_for(main_(), 240))
log("meta", "done")

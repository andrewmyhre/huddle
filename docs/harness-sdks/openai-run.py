# Throwaway prototype for IMM-2054: OpenAI Agents SDK against local Ollama (OpenAI-compatible /v1).
# Captures RunHooks, outer stream events, nested as_tool on_stream events and tracing spans as JSONL.
import asyncio, json, os, sys, tempfile, time, datetime
from openai import AsyncOpenAI
from agents import (Agent, Runner, RunHooks, function_tool, OpenAIChatCompletionsModel,
                    set_trace_processors, ModelSettings)
from agents.tracing import TracingProcessor

OUT = sys.argv[1] if len(sys.argv) > 1 else "stream.jsonl"
MODE = sys.argv[2] if len(sys.argv) > 2 else "tool"  # tool | parallel | handoff | approval
T0 = time.time()
fh = open(OUT, "w")


def ser(x, depth=0):
    if depth > 4:
        return repr(x)[:200]
    if x is None or isinstance(x, (str, int, float, bool)):
        return x
    if isinstance(x, dict):
        return {str(k): ser(v, depth + 1) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [ser(v, depth + 1) for v in x]
    if hasattr(x, "model_dump"):
        try:
            return x.model_dump(exclude_none=True)
        except Exception:
            pass
    if isinstance(x, Agent):
        return {"agent": x.name}
    if hasattr(x, "__dict__"):
        return {"_type": type(x).__name__, **{k: ser(v, depth + 1) for k, v in vars(x).items()
                                             if not k.startswith("_") and k not in ("agent", "context", "usage")}}
    return repr(x)[:200]


def log(kind, data):
    fh.write(json.dumps({"t": datetime.datetime.now(datetime.timezone.utc).isoformat(),
                         "ms": int((time.time() - T0) * 1000), "kind": kind, "data": ser(data)}) + "\n")
    fh.flush()


class Spans(TracingProcessor):
    def on_trace_start(self, trace): log("trace_start", {"trace_id": trace.trace_id, "name": trace.name})
    def on_trace_end(self, trace): log("trace_end", {"trace_id": trace.trace_id})
    def on_span_start(self, span): log("span_start", {"span_id": span.span_id, "parent_id": span.parent_id, "data": span.span_data.export()})
    def on_span_end(self, span): log("span_end", {"span_id": span.span_id, "parent_id": span.parent_id, "error": span.error, "data": span.span_data.export()})
    def shutdown(self): pass
    def force_flush(self): pass


set_trace_processors([Spans()])  # replaces the default exporter, so nothing is sent to OpenAI


class Hooks(RunHooks):
    def __init__(self, label): self.label = label
    async def on_agent_start(self, ctx, agent): log("hook", {"run": self.label, "event": "agent_start", "agent": agent.name})
    async def on_agent_end(self, ctx, agent, output): log("hook", {"run": self.label, "event": "agent_end", "agent": agent.name, "output": str(output)[:300]})
    async def on_handoff(self, context, from_agent, to_agent): log("hook", {"run": self.label, "event": "handoff", "from": from_agent.name, "to": to_agent.name})
    async def on_tool_start(self, ctx, agent, tool): log("hook", {"run": self.label, "event": "tool_start", "agent": agent.name, "tool": tool.name, "tool_call_id": getattr(ctx, "tool_call_id", None)})
    async def on_tool_end(self, ctx, agent, tool, result): log("hook", {"run": self.label, "event": "tool_end", "agent": agent.name, "tool": tool.name, "tool_call_id": getattr(ctx, "tool_call_id", None), "result": str(result)[:300]})
    async def on_llm_start(self, ctx, agent, system_prompt, input_items): log("hook", {"run": self.label, "event": "llm_start", "agent": agent.name})
    async def on_llm_end(self, ctx, agent, response): log("hook", {"run": self.label, "event": "llm_end", "agent": agent.name})


work = tempfile.mkdtemp(prefix="work-", dir=os.path.dirname(os.path.abspath(__file__)))
for n in ["a.txt", "b.txt", "c.txt"]:
    open(os.path.join(work, n), "w").write(n)
os.mkdir(os.path.join(work, "sub"))
for n in ["d.txt", "e.txt"]:
    open(os.path.join(work, "sub", n), "w").write(n)


@function_tool(needs_approval=(MODE == "approval"))
def list_files(directory: str) -> str:
    """List the entries of a directory, one per line."""
    return "\n".join(sorted(os.listdir(directory)))


client = AsyncOpenAI(base_url="http://192.168.77.11:11434/v1", api_key="ollama")  # dummy key
model = OpenAIChatCompletionsModel(model="qwen3.8:27b", openai_client=client)

counter = Agent(name="counter", model=model,
                instructions="You count files. Call list_files on the directory you are given, then reply with just the number of entries.",
                tools=[list_files])


async def nested_stream(ev):
    e = ev["event"]
    tc = ev.get("tool_call")
    d = {"agent": ev["agent"].name, "tool_call_id": getattr(tc, "call_id", None), "type": e.type}
    if e.type == "run_item_stream_event":
        d["name"] = e.name
        d["item"] = {"type": e.item.type, "raw": ser(e.item.raw_item)}
    elif e.type == "agent_updated_stream_event":
        d["new_agent"] = e.new_agent.name
    else:
        d["raw_type"] = getattr(e.data, "type", None)
        if d["raw_type"] and "delta" in d["raw_type"]:
            return  # skip token deltas to keep the file small
    log("nested_stream", d)


if MODE == "handoff":
    main = Agent(name="orchestrator", model=model,
                 instructions="You never count files yourself. Hand off to the counter agent.",
                 handoffs=[counter])
    prompt = f"How many entries are in the directory {work}?"
else:
    tool = counter.as_tool("count_files", "Starts a sub-agent that counts the entries in one directory. Input: the directory path.",
                           on_stream=nested_stream, hooks=Hooks("nested"))
    main = Agent(name="orchestrator", model=model, tools=[tool],
                 model_settings=ModelSettings(parallel_tool_calls=True),
                 instructions="You never count files yourself. Use the count_files tool, which runs a sub-agent.")
    prompt = (f"Count the entries in {work} and in {work}/sub. Call count_files twice in the same response, in parallel." if MODE == "parallel"
              else f"How many entries are in the directory {work}? Use count_files.")


async def consume(result):
    async for e in result.stream_events():
        d = {"type": e.type}
        if e.type == "run_item_stream_event":
            d["name"] = e.name
            d["item"] = {"type": e.item.type, "agent": e.item.agent.name, "raw": ser(e.item.raw_item)}
        elif e.type == "agent_updated_stream_event":
            d["new_agent"] = e.new_agent.name
        else:
            d["raw_type"] = getattr(e.data, "type", None)
            if d["raw_type"] and "delta" in d["raw_type"]:
                continue
        log("stream", d)


async def main_():
    log("meta", {"mode": MODE, "work": work, "prompt": prompt})
    result = Runner.run_streamed(main, prompt, hooks=Hooks("outer"), max_turns=10)
    await consume(result)
    while result.interruptions:
        state = result.to_state()
        for it in result.interruptions:
            log("interruption", {"type": type(it).__name__, "agent": it.agent.name, "raw": ser(it.raw_item)})
            state.approve(it)
        result = Runner.run_streamed(main, state, hooks=Hooks("outer-resumed"), max_turns=10)
        await consume(result)
    log("final", str(result.final_output))


asyncio.run(asyncio.wait_for(main_(), 300))
log("meta", "done")

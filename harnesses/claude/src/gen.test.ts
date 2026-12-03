import { describe, it, expect } from 'vitest';
import { create, toBinary, fromBinary } from '@bufbuild/protobuf';
import {
  FromHarnessSchema,
  HookCategory,
  HookSource,
  type FromHarness,
  type Hello,
  type AgentEvent,
  type Hook,
} from './gen/huddle/harness/v1/harness_pb.js';

// Narrow a FromHarness oneof to a known case, failing the test if it is not
// set (the oneof is a { case, value } union, so this is the type-safe read).
function requireHello(frame: FromHarness): Hello {
  if (frame.msg.case !== 'hello') throw new Error('expected hello, got ' + frame.msg.case);
  return frame.msg.value;
}
function requireAgentEvent(frame: FromHarness): AgentEvent {
  if (frame.msg.case !== 'agentEvent') {
    throw new Error('expected agentEvent, got ' + frame.msg.case);
  }
  return frame.msg.value;
}
function requireHook(event: AgentEvent): Hook {
  if (event.kind.case !== 'hook') throw new Error('expected hook, got ' + event.kind.case);
  return event.kind.value;
}

// A FromHarness whose oneof carries a Hello.
const helloMsg = create(FromHarnessSchema, {
  msg: {
    case: 'hello',
    value: {
      harnessId: 'claude-harness',
      harnessKind: 'claude-agent-sdk',
      harnessVersion: '0.1.0',
      capabilities: { subagentTools: true, hookNames: ['PreToolUse'] },
    },
  },
});

// A FromHarness whose oneof carries an AgentEvent, whose own oneof is a Hook.
const eventMsg = create(FromHarnessSchema, {
  msg: {
    case: 'agentEvent',
    value: {
      agentId: 'agent-1',
      seq: 1n,
      kind: {
        case: 'hook',
        value: {
          name: 'PreToolUse',
          payloadJson: '{"tool":"Bash","command":"ls"}',
          category: HookCategory.TOOL,
          source: HookSource.HOOK,
        },
      },
    },
  },
});

describe('generated proto types', () => {
  it('round-trips a Hello through toBinary/fromBinary', () => {
    const back = fromBinary(FromHarnessSchema, toBinary(FromHarnessSchema, helloMsg));
    const hello = requireHello(back);
    expect(hello.harnessId).toBe('claude-harness');
    expect(hello.harnessKind).toBe('claude-agent-sdk');
    expect(hello.harnessVersion).toBe('0.1.0');
    expect(hello.capabilities?.subagentTools).toBe(true);
    expect(hello.capabilities?.hookNames).toEqual(['PreToolUse']);
  });

  it('round-trips an AgentEvent carrying a Hook', () => {
    const back = fromBinary(FromHarnessSchema, toBinary(FromHarnessSchema, eventMsg));
    const event = requireAgentEvent(back);
    expect(event.agentId).toBe('agent-1');
    expect(event.seq).toBe(1n);
    const hook = requireHook(event);
    expect(hook.name).toBe('PreToolUse');
    expect(hook.payloadJson).toBe('{"tool":"Bash","command":"ls"}');
    expect(hook.category).toBe(HookCategory.TOOL);
    expect(hook.source).toBe(HookSource.HOOK);
  });
});


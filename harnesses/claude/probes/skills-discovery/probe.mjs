// IMM-2879 probe: where does the real bundled CLI discover a skill, with the
// harness's settingSources [] ? One plain-text turn through the Agent SDK's
// query(), against the loopback fake API. Run only through run.sh (env -i,
// strace loopback guard). Usage: node probe.mjs <out.json> <case>
//   case: omitted | all | named | none
import { writeFileSync } from 'node:fs';

const [, , outFile, kase] = process.argv;
const base = process.env.ANTHROPIC_BASE_URL ?? '';
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base) || process.env.ANTHROPIC_API_KEY !== 'sk-ant-fake-probe-key') {
  process.stderr.write('probe: refusing to run against anything but the loopback fake\n');
  process.exit(2);
}
const { query } = await import('@anthropic-ai/claude-agent-sdk');
const options = { cwd: process.cwd(), settingSources: [], env: { ...process.env }, persistSession: false, tools: ['Read', 'Skill'], allowedTools: [] };
if (kase === 'all') options.skills = 'all';
if (kase === 'named') options.skills = ['probe-skill'];
if (kase === 'none') options.skills = [];
if (kase === 'user' || kase === 'usernamed') options.settingSources = ['user'];
if (kase === 'usernamed') options.skills = ['probe-skill'];
if (kase === 'plugin') { options.plugins = [{ type: 'local', path: process.env.PROBE_PLUGIN }]; options.skills = 'all'; }
if (kase === 'pluginomit' || kase === 'pluginnamed' || kase === 'pluginnone') { options.plugins = [{ type: 'local', path: process.env.PROBE_PLUGIN }]; if (kase === 'pluginnamed') options.skills = ['probeplug:probe-skill']; if (kase === 'pluginnone') options.skills = []; }
const record = { case: kase, skillsOption: options.skills ?? '(omitted)', init: undefined, result: undefined };
const q = query({ prompt: 'IMM2224-PROBE say hi', options });
for await (const m of q) {
  if (m.type === 'system' && m.subtype === 'init') record.init = { skills: m.skills, slash_commands: m.slash_commands, tools: m.tools };
  if (m.type === 'result') record.result = m.subtype;
}
writeFileSync(outFile, JSON.stringify(record, null, 2));
process.stdout.write(JSON.stringify(record) + '\n');

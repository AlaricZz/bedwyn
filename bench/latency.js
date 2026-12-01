import http from 'k6/http';
import exec from 'k6/execution';
import { fail } from 'k6';
import { Rate, Trend } from 'k6/metrics';

const route = __ENV.ROUTE || 'gateway';
const gateway = __ENV.BEDWYN_URL || 'http://127.0.0.1:8080/mcp';
const fixture = __ENV.BEDWYN_UPSTREAM_URL || 'http://127.0.0.1:18081';
const success = new Rate('ticket_success');
const latency = new Trend('ticket_e2e_ms', true);

if (!['direct', 'gateway'].includes(route)) throw new Error('ROUTE must be direct or gateway');
if (route === 'gateway' && !__ENV.BEDWYN_TOKEN) throw new Error('Set BEDWYN_TOKEN');

export const options = {
  scenarios: {
    fast: {
      executor: 'constant-arrival-rate',
      rate: Number(__ENV.RATE || 20),
      timeUnit: '1s',
      duration: __ENV.DURATION || '30s',
      preAllocatedVUs: Number(__ENV.VUS || 16),
      maxVUs: Number(__ENV.VUS || 16),
    },
  },
  // Avoid one metric series per synthetic ticket ID.
  systemTags: ['method', 'name', 'status', 'scenario', 'error_code'],
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
  thresholds: { ticket_success: ['rate>=0.999'], dropped_iterations: ['count==0'] },
};

function rpc(message, negotiated) {
  const headers = {
    'Content-Type': 'application/json',
    Accept: 'application/json, text/event-stream',
    Authorization: 'Bearer ' + __ENV.BEDWYN_TOKEN,
  };
  if (negotiated) {
    headers['MCP-Protocol-Version'] = negotiated.version;
    if (negotiated.session) headers['Mcp-Session-Id'] = negotiated.session;
  }
  return http.post(gateway, JSON.stringify({ jsonrpc: '2.0', ...message }), {
    headers, timeout: '5s', tags: { name: 'mcp/' + message.method },
  });
}

function resultOf(response, id) {
  if (response.status !== 200) throw new Error('MCP HTTP status ' + response.status);
  const isStream = (response.headers['Content-Type'] || '').includes('text/event-stream');
  const messages = isStream
    ? response.body.trim().split(/\r?\n\r?\n/).map(block =>
        block.split(/\r?\n/).filter(line => line.startsWith('data:'))
          .map(line => line.slice(5).trimStart()).join('\n'))
        .filter(Boolean).map(data => JSON.parse(data))
    : [response.json()];
  const match = messages.find(message => message.id === id);
  if (!match || match.error || !match.result) throw new Error('Missing successful MCP result');
  return match.result;
}

function readTicket(id, number, negotiated) {
  if (route === 'direct') {
    const r = http.get(fixture + '/tickets/' + id, { timeout: '5s', tags: { name: 'GET ticket' } });
    if (r.status !== 200) throw new Error('Fixture HTTP status ' + r.status);
    return r.json();
  }
  const r = rpc({ id: number, method: 'tools/call', params: { name: 'get_ticket', arguments: { id } } }, negotiated);
  const result = resultOf(r, number);
  if (result.isError) throw new Error('MCP tool returned an error');
  return JSON.parse(result.content[0].text);
}

export function setup() {
  let negotiated = {};
  if (route === 'gateway') {
    const response = rpc({ id: 1, method: 'initialize', params: {
      protocolVersion: '2025-11-25', capabilities: {}, clientInfo: { name: 'bedwyn-k6', version: '0.1' },
    } });
    negotiated = { version: resultOf(response, 1).protocolVersion, session: response.headers['Mcp-Session-Id'] };
    const ready = rpc({ method: 'notifications/initialized' }, negotiated);
    if (ready.status !== 202) fail('MCP initialization notification returned ' + ready.status);
  }
  for (let n = 0; n < 10; n++) {
    if (readTicket('WARMUP', n + 2, negotiated).id !== 'WARMUP') fail('Warm-up returned the wrong ticket');
  }
  return negotiated;
}

export default function (negotiated) {
  const n = exec.scenario.iterationInTest;
  const id = 'OPS-' + n;
  const started = Date.now();
  let ok = false;
  try {
    const body = readTicket(id, n + 100, negotiated);
    ok = body.id === id && body.kind === 'ticket' && body.provider === 'fixture-a';
    if (ok) latency.add(Date.now() - started);
  } finally {
    success.add(ok);
  }
}

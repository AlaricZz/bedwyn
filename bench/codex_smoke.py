"""Call the fixture through the installed Codex app-server MCP client (no model turn)."""
import asyncio
import json
import os
import tempfile
from pathlib import Path


async def check(cwd):
    url = json.dumps(os.environ["BEDWYN_URL"])
    settings = 'mcp_servers={bedwyn={url=' + url + ',bearer_token_env_var="BEDWYN_TOKEN"}}'
    client_env = {key: value for key, value in os.environ.items()
                  if key != "BEDWYN_ADMIN_TOKEN" and not key.startswith("BEDWYN_CLIENTS_")}
    process = await asyncio.create_subprocess_exec(
        "codex", "app-server", "--listen", "stdio://", "-c", settings,
        "-c", "analytics.enabled=false",
        stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE,
        cwd=cwd, env=client_env, limit=2**20,
    )

    async def send(message):
        process.stdin.write((json.dumps(message) + "\n").encode())
        await process.stdin.drain()

    async def request(number, method, params):
        await send({"id": number, "method": method, "params": params})
        async with asyncio.timeout(45):
            while line := await process.stdout.readline():
                message = json.loads(line)
                if message.get("id") != number or "method" in message:
                    continue
                if "error" in message:
                    raise RuntimeError(f"{method}: {message['error'].get('message')}")
                return message["result"]
        raise RuntimeError(f"Codex exited during {method}")

    try:
        await request(1, "initialize", {"clientInfo": {"name": "bedwyn-smoke", "version": "0.1"}})
        await send({"method": "initialized", "params": {}})
        started = await request(2, "thread/start", {
            "cwd": str(cwd), "ephemeral": True, "sandbox": "read-only", "approvalPolicy": "never",
        })
        thread = started["thread"]["id"]
        inventory = await request(3, "mcpServerStatus/list", {
            "threadId": thread, "serverName": "bedwyn", "detail": "toolsAndAuthOnly",
        })
        names = sorted(inventory["data"][0]["tools"])
        if "get_ticket" not in names:
            raise RuntimeError("Codex did not discover get_ticket")
        result = await request(4, "mcpServer/tool/call", {
            "threadId": thread, "server": "bedwyn", "tool": "get_ticket", "arguments": {"id": "CODEX-42"},
        })
        if result.get("isError"):
            raise RuntimeError("Codex received a tool error")
        body = json.loads(result["content"][0]["text"])
        if (body["id"], body["provider"], body["kind"]) != ("CODEX-42", "fixture-a", "ticket"):
            raise RuntimeError("Unexpected fixture response")
        print(f"Codex tools={','.join(names)} get_ticket={body['id']} "
              f"provider={body['provider']} sequence={body['sequence']}", flush=True)
    finally:
        process.stdin.close()
        try:
            await asyncio.wait_for(process.wait(), timeout=3)
        except TimeoutError:
            process.terminate()
            await process.wait()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="bedwyn-codex-") as temp:
        asyncio.run(check(Path(temp)))

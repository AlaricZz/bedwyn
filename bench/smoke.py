# /// script
# requires-python = ">=3.11"
# dependencies = ["mcp==1.29.0"]
# ///
"""Exercise the local Bedwyn fixture through an independent MCP client."""
import argparse
import asyncio
import json
import os
import ssl
import time
from datetime import timedelta

import httpx
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client


async def read(session, tool, kind, identifier):
    started = time.monotonic()
    result = await session.call_tool(tool, {"id": identifier}, read_timeout_seconds=timedelta(seconds=50))
    if result.isError:
        raise RuntimeError(f"{tool} returned a tool error")
    body = json.loads(result.content[0].text)
    if (body["kind"], body["id"], body["provider"]) != (kind, identifier, "fixture-a"):
        raise RuntimeError(f"{tool} returned an unexpected upstream result")
    print(f"{tool} {identifier} provider={body['provider']} sequence={body['sequence']} "
          f"elapsed={time.monotonic() - started:.3f}s", flush=True)
    return body["sequence"]


async def main(slow, proxy_cert):
    url = os.getenv("BEDWYN_URL", "http://127.0.0.1:8080/mcp")
    token = os.environ["BEDWYN_TOKEN"]
    verify = ssl.create_default_context(cafile=proxy_cert) if proxy_cert else True
    headers = {"Host": "bedwyn.example.test"} if proxy_cert else {}
    async with httpx.AsyncClient(timeout=50, trust_env=False, verify=verify, headers=headers) as http:
        if proxy_cert:
            admin = await http.get(url.removesuffix("/mcp") + "/admin/openapi/publication",
                                   headers={"Authorization": "Bearer " + os.environ["BEDWYN_ADMIN_TOKEN"]})
            if admin.status_code != 404:
                raise RuntimeError(f"Expected the TLS proxy to block admin access, received {admin.status_code}")
            print("Nginx TLS verified, public Host routed, admin=404", flush=True)
        rejection = await http.post(url, json={})
        if rejection.status_code != 401:
            raise RuntimeError(f"Expected HTTP 401 without a bearer, received {rejection.status_code}")
        http.headers["Authorization"] = f"Bearer {token}"
        async with streamable_http_client(url, http_client=http) as (reader, writer, _):
            async with ClientSession(reader, writer) as session:
                info = await session.initialize()
                tools = {tool.name for tool in (await session.list_tools()).tools}
                expected = {"get_ticket", "get_report"} if slow else {"get_ticket"}
                if tools != expected:
                    raise RuntimeError(f"Unexpected tools: {tools}")
                print(f"protocol={info.protocolVersion} tools={','.join(sorted(tools))} anonymous=401", flush=True)
                first = await read(session, "get_ticket", "ticket", "OPS-42")
                second = await read(session, "get_ticket", "ticket", "OPS-43")
                if second <= first:
                    raise RuntimeError("Upstream sequence did not advance")
                invalid = await session.call_tool("get_ticket", {"id": "not/a/ticket"})
                if not invalid.isError:
                    raise RuntimeError("Invalid identifier was accepted")
                if slow:
                    await read(session, "get_report", "report", "WEEK-7")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--slow", action="store_true", help="Also wait for the 30-second report")
    parser.add_argument("--proxy-cert", help="Trust this local TLS certificate and check the public proxy")
    args = parser.parse_args()
    asyncio.run(main(args.slow, args.proxy_cert))

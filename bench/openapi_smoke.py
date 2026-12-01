# /// script
# requires-python = ">=3.11"
# dependencies = ["mcp==1.29.0"]
# ///
"""Exercise the admin API and two independent service identities against a running gateway."""
import argparse
import asyncio
from contextlib import asynccontextmanager
import json
import os
from pathlib import Path

import httpx
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client
from mcp.shared.exceptions import McpError


URL = os.environ["BEDWYN_URL"]
ADMIN = URL.removesuffix("/mcp") + "/admin/openapi"
FILE = Path(__file__).resolve().parents[1] / "examples/tickets.openapi.yaml"


@asynccontextmanager
async def session(token):
    async with httpx.AsyncClient(headers={"Authorization": "Bearer " + token}, trust_env=False) as http:
        async with streamable_http_client(URL, http_client=http) as (reader, writer, _):
            async with ClientSession(reader, writer) as client:
                await client.initialize()
                yield client


async def admin(http, method, path, expected=200, **kwargs):
    response = await http.request(method, ADMIN + path, **kwargs)
    if response.status_code != expected:
        raise AssertionError(f"{method} {path}: expected {expected}, got {response.status_code} {response.text}")
    if expected in (400, 409, 502):
        assert response.json().get("detail"), response.text
    return response.json() if response.is_success else None


async def catalog(client, *expected):
    tools = {tool.name: tool for tool in (await client.list_tools()).tools}
    assert set(tools) == set(expected), tools
    return tools


async def denied(client, tool, arguments):
    try:
        await client.call_tool(tool, arguments)
    except McpError as error:
        assert error.error.code == -32602, error
    else:
        raise AssertionError(f"Direct call to unpublished or ungranted {tool} was accepted")


async def ticket(client, tool, key, identifier):
    result = await client.call_tool(tool, {key: identifier})
    assert not result.isError, result
    body = json.loads(result.content[0].text)
    assert (body["kind"], body["id"], body["provider"]) == ("ticket", identifier, "fixture-a"), body
    return body["sequence"]


async def stage(http, name, content, media="application/yaml", expected=200):
    return await admin(http, "POST", "/import", expected, params={"operationId": name},
                       content=content, headers={"Content-Type": media})


async def publish(http, reader, observer):
    document = FILE.read_bytes()
    assert (await admin(http, "GET", "/publication")) == {"version": 0, "tools": {}}
    await admin(http, "GET", "/publication", 403,
                headers={"Authorization": "Bearer " + os.environ["BEDWYN_CLIENTS_READER"]})
    await admin(http, "GET", "/publication", 401, headers={"Authorization": "Bearer unknown"})
    assert (await http.post(URL, json={})).status_code == 403
    assert (await http.post(URL, json={}, headers={"Authorization": "Bearer unknown"})).status_code == 401
    draft = await stage(http, "get_ticket", document)
    path = "/drafts/" + draft["id"]
    assert draft["operation"]["path"] == "/tickets/{id}"
    grants = {"subjects": ["reader"]}
    await catalog(reader)
    await denied(reader, "get_ticket", {"id": "BEFORE"})
    await admin(http, "POST", path + "/publish", 409, json=grants)
    await admin(http, "POST", path + "/try", 400, json={"id": "not a ticket"})
    await admin(http, "POST", path + "/publish", 409, json=grants)
    preview = await admin(http, "POST", path + "/try", json={"id": "OPS-TRY"})
    assert (preview["id"], preview["kind"], preview["provider"]) == ("OPS-TRY", "ticket", "fixture-a")
    await catalog(reader)
    await admin(http, "POST", path + "/publish", 400, json={"subjects": ["unknown"]})
    publication = await admin(http, "POST", path + "/publish", json=grants)
    assert publication["version"] == 1 and publication["tools"]["get_ticket"]["subjects"] == ["reader"]
    assert publication["tools"]["get_ticket"]["upstreamUrl"] == os.environ["BEDWYN_UPSTREAM_URL"]
    tools = await catalog(reader, "get_ticket")
    schema = tools["get_ticket"].inputSchema
    assert schema["required"] == ["id"] and "pattern" in schema["properties"]["id"]
    await catalog(observer)
    await denied(observer, "get_ticket", {"id": "NO-GRANT"})
    invalid = await reader.call_tool("get_ticket", {"id": "not a ticket"})
    assert invalid.isError
    seq = await ticket(reader, "get_ticket", "id", "OPS-42")
    assert seq == preview["sequence"] + 1
    print(f"v1 preview OPS-TRY #{preview['sequence']}, reader get_ticket OPS-42 #{seq}, observer denied", flush=True)

    # A failed replacement must leave the actual MCP catalog and its permissions intact.
    await stage(http, "get_ticket", b"openapi: [", expected=400)
    await stage(http, "get_ticket", document.replace(b"    get:", b"    post:", 1), expected=400)
    await stage(http, "get_ticket", document.replace(b"#/components/parameters/id", b"shared.yaml#/parameters/id"), expected=400)
    await stage(http, "get_ticket", document.replace(b"required: true", b'required: "true"'), expected=400)
    await stage(http, "get_ticket", document.replace(b"pattern: '^[A-Za-z0-9_-]{1,64}$'", b"minLength: -1"), expected=400)
    broken = await stage(http, "get_ticket", document.replace(b"/tickets/{id}", b"/missing/{id}"))
    broken_path = "/drafts/" + broken["id"]
    await admin(http, "POST", broken_path + "/try", 502, json={"id": "OPS-TRY"})
    await admin(http, "POST", broken_path + "/publish", 409, json=grants)
    assert (await admin(http, "GET", "/publication"))["version"] == 1
    await catalog(reader, "get_ticket")
    assert await ticket(reader, "get_ticket", "id", "STILL-LIVE") == seq + 1

    # Different operationId and parameter name in a 3.0 JSON file, same real upstream.
    other = {"openapi": "3.0.3", "info": {"title": "Cases", "version": "1"}, "servers": [{"url": "/ignored-upstream"}],
             "paths": {"/tickets/{caseKey}": {"get": {"operationId": "lookup_case",
                 "parameters": [{"in": "path", "name": "caseKey", "required": True, "schema": {"type": "string"}}],
                 "responses": {"200": {"description": "Ticket", "content": {"application/json": {}}}}}}}}
    alias = await stage(http, "lookup_case", json.dumps(other).encode(), "application/json")
    alias_path = "/drafts/" + alias["id"]
    await admin(http, "POST", alias_path + "/try", json={"caseKey": "CASE-TRY"})
    assert (await admin(http, "POST", alias_path + "/publish", json={"subjects": ["observer"]}))["version"] == 2
    await catalog(reader, "get_ticket")
    await catalog(observer, "lookup_case")
    await denied(reader, "lookup_case", {"caseKey": "NO-GRANT"})
    await ticket(observer, "lookup_case", "caseKey", "CASE-1")
    print("v2 alternate JSON operation imported, each service sees its own grant, failed replacement isolated", flush=True)


async def restore(http, reader, observer):
    assert (await admin(http, "GET", "/publication"))["version"] == 2
    await catalog(reader, "get_ticket")
    await catalog(observer, "lookup_case")
    seq = await ticket(reader, "get_ticket", "id", "AFTER-RESTART")
    replacement = await stage(http, "get_ticket", FILE.read_bytes())
    path = "/drafts/" + replacement["id"]
    await admin(http, "POST", path + "/try", json={"id": "TRANSFER-TRY"})
    assert (await admin(http, "POST", path + "/publish", json={"subjects": ["observer"]}))["version"] == 3
    await catalog(reader)
    await denied(reader, "get_ticket", {"id": "FORMER-READER"})
    await catalog(observer, "get_ticket", "lookup_case")
    assert await ticket(observer, "get_ticket", "id", "AFTER-TRANSFER") == seq + 2
    print("v3 get_ticket reassigned from reader to observer on existing MCP sessions", flush=True)

    stale = await stage(http, "get_ticket", FILE.read_bytes())
    path = "/drafts/" + stale["id"]
    await admin(http, "POST", path + "/try", json={"id": "RETRY"})
    assert (await admin(http, "DELETE", "/tools/get_ticket"))["version"] == 4
    await admin(http, "POST", path + "/publish", 409, json={"subjects": ["reader"]})
    await catalog(reader)
    await denied(reader, "get_ticket", {"id": "REVOKED"})
    await catalog(observer, "lookup_case")
    await denied(observer, "get_ticket", {"id": "REVOKED"})
    assert await ticket(observer, "lookup_case", "caseKey", "STILL-ALLOWED") == seq + 4
    print("v4 get_ticket revoked on existing sessions, stale tested draft refused, lookup_case still works", flush=True)


async def main(phase):
    async with httpx.AsyncClient(headers={"Authorization": "Bearer " + os.environ["BEDWYN_ADMIN_TOKEN"]},
                                 trust_env=False, timeout=50) as http:
        async with session(os.environ["BEDWYN_CLIENTS_READER"]) as reader, session(os.environ["BEDWYN_CLIENTS_OBSERVER"]) as observer:
            if phase == "publish":
                await publish(http, reader, observer)
            elif phase == "restore":
                await restore(http, reader, observer)
            else:
                publication = await admin(http, "GET", "/publication")
                assert publication["version"] == 4 and set(publication["tools"]) == {"lookup_case"}
                assert publication["tools"]["lookup_case"]["upstreamUrl"] != os.environ["BEDWYN_UPSTREAM_URL"]
                stored = Path(os.environ["BEDWYN_CATALOG_FILE"]).read_text()
                assert json.loads(stored) == publication
                assert all(os.environ[key] not in stored for key in
                           ("BEDWYN_ADMIN_TOKEN", "BEDWYN_CLIENTS_READER", "BEDWYN_CLIENTS_OBSERVER"))
                await catalog(reader)
                await denied(reader, "get_ticket", {"id": "REVOKED"})
                await catalog(observer, "lookup_case")
                await denied(observer, "get_ticket", {"id": "REVOKED"})
                await ticket(observer, "lookup_case", "caseKey", "FINAL")
                print("v4 revocation survived restart, lookup_case still reaches its previewed upstream after the default URL changed", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("phase", choices=["publish", "restore", "revoked"])
    asyncio.run(main(parser.parse_args().phase))

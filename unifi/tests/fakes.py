"""An in-memory UniFi console with the Client interface the sections use"""

import copy
import uuid
from typing import Any

from unifisync.api import ApiError


class FakeClient:
    def __init__(self) -> None:
        # endpoint => list of entities (classic and v2 API)
        self.classic_store: dict[str, list[dict[str, Any]]] = {}
        self.calls: list[tuple[str, str]] = []
        # Bodies whose create raises (e.g. a refused wildcard)
        self.refuse: list[dict[str, Any]] = []

    def add(self, endpoint: str, entity: dict[str, Any]) -> str:
        entity = copy.deepcopy(entity)
        entity.setdefault("_id", str(uuid.uuid4()))
        self.classic_store.setdefault(endpoint, []).append(entity)
        entity_id: str = entity["_id"]
        return entity_id

    def rows(self, endpoint: str) -> list[dict[str, Any]]:
        return copy.deepcopy(self.classic_store.get(endpoint, []))

    def v2(self, method: str, endpoint: str, body: Any = None) -> Any:
        self.calls.append((f"v2 {method}", endpoint))
        if endpoint.startswith("wireguard/"):
            return self._wireguard(method, endpoint, body)
        parts = endpoint.split("/")
        if parts[-1] == "batch-delete":
            rows = self.classic_store.get("/".join(parts[:-1]), [])
            rows[:] = [r for r in rows if r["_id"] not in body]
            return []
        if parts[-1] == "batch-reorder":
            self._reorder(self.classic_store.get("/".join(parts[:-1]), []), body)
            return []
        if method == "GET":
            return self.rows(endpoint)
        if method == "POST":
            if any(all(body.get(k) == v for k, v in r.items()) for r in self.refuse):
                raise ApiError("refused", 400)
            rows = self.classic_store.setdefault(endpoint, [])
            index = max((r.get("index", 0) for r in rows), default=0) + 1
            row = {**copy.deepcopy(body), "_id": str(uuid.uuid4()), "index": index}
            rows.append(row)
            return copy.deepcopy(row)
        rows = self.classic_store.get("/".join(parts[:-1]), [])
        row = next(r for r in rows if r["_id"] == parts[-1])
        if method == "PUT":
            keep: dict[str, Any] = {
                k: row[k] for k in ("index", "predefined") if k in row
            }
            row.clear()
            row.update({**copy.deepcopy(body), **keep, "_id": parts[-1]})
        elif method == "DELETE":
            rows.remove(row)
        return copy.deepcopy(row)

    @staticmethod
    def _reorder(rows: list[dict[str, Any]], body: dict[str, Any]) -> None:
        """Renumbers a zone pair: before, the predefined ones, after"""
        pair = (body["source_zone_id"], body["destination_zone_id"])
        in_pair = [
            r
            for r in rows
            if (r["source"]["zone_id"], r["destination"]["zone_id"]) == pair
        ]
        predefined = sorted(
            (r for r in in_pair if r.get("predefined")), key=lambda r: r["index"]
        )
        by_id = {r["_id"]: r for r in in_pair}
        ordered = (
            [by_id[i] for i in body["before_predefined_ids"]]
            + predefined
            + [by_id[i] for i in body["after_predefined_ids"]]
        )
        assert len(ordered) == len(in_pair), "reorder must name every policy"
        indices = sorted(r["index"] for r in in_pair)
        for row, index in zip(ordered, indices):
            row["index"] = index

    def _wireguard(self, method: str, endpoint: str, body: Any) -> Any:
        """WireGuard peers: wireguard/<network>/users[/batch|/batch_delete]"""
        parts = endpoint.split("/")
        users = "/".join(parts[:3])
        rows = self.classic_store.setdefault(users, [])
        if method == "GET":
            return copy.deepcopy(rows)
        if parts[-1] == "batch_delete":
            rows[:] = [r for r in rows if r["_id"] not in body]
            return []
        if method == "POST":
            for peer in body:
                rows.append({**peer, "_id": str(uuid.uuid4())})
            return []
        for peer in body:
            row = next(r for r in rows if r["_id"] == peer["_id"])
            row.clear()
            row.update(peer)
        return []

    def classic(self, method: str, endpoint: str, body: Any = None) -> list[Any]:
        self.calls.append((method, endpoint))
        parts = endpoint.split("/")
        if method == "GET":
            return copy.deepcopy(self.classic_store.get(endpoint, []))
        if endpoint == "group/user":
            for obj in body["objects"]:
                self.classic_store.setdefault("rest/user", []).append(
                    {**obj["data"], "_id": str(uuid.uuid4())}
                )
            return []
        if method == "POST" and endpoint.startswith("set/setting/"):
            # Upserts the setting, like the console
            settings = self.classic_store.setdefault("get/setting", [])
            live = next((r for r in settings if r.get("key") == parts[-1]), None)
            if live is None:
                settings.append({**body, "_id": str(uuid.uuid4())})
            else:
                live.update(body)
            return []
        if method == "PUT" and parts[0] == "rest" and parts[1] == "device":
            # Device PUTs take partial bodies; the devices live in stat/device
            row = next(
                r for r in self.classic_store["stat/device"] if r["_id"] == parts[-1]
            )
            row.update(body)
            return []
        if method == "POST":
            self.classic_store.setdefault(endpoint, []).append(
                {**body, "_id": str(uuid.uuid4())}
            )
            return []
        collection = "/".join(parts[:-1])
        rows = self.classic_store.get(collection, [])
        row = next(r for r in rows if r["_id"] == parts[-1])
        if method == "PUT":
            row.clear()
            row.update({**body, "_id": parts[-1]})
        elif method == "DELETE":
            rows.remove(row)
        return []

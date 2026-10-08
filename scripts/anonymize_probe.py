#!/usr/bin/env python3
"""Turn a tools/intra-probe capture into anonymised fixtures for internal/intra.

    scripts/anonymize_probe.py probe-out internal/intra/testdata

Reads raw/me.json, raw/users_scale_teams.json and raw/slots_plain.json and
writes me.json, scale_teams.json, slots.json and projects.json in the intra's
own JSON format, with every person replaced: user ids are renumbered from
100001 in order of appearance, logins become user01, user02, ..., and names,
emails, phones, images, comments, feedback and repository fields are blanked
or replaced by decoys. Scale team, team and slot ids are renumbered too
(they resolve to people on the intra). Scale and project ids, timestamps,
flags and durations are kept, since that is what the decoders and the sync
engine are tested on.

When the capture also has raw/scale_teams_future.json (the upcoming
evaluations from /v2/me/scale_teams?filter[future]=true) it is written as
scale_teams_future.json, numbered after the completed ones so the two files
can be loaded together. An object the intra sent without a `team` key stays
without one: that is the shape the decoders have to accept.

The script prints the number of distinct people it replaced and refuses to
write if any original login still appears in the output.
"""
import json
import os
import sys

BASE = "https://api.intra.42.fr"


class Ids:
    """Renumbers one id namespace (teams, scale teams, slots...) from base+1
    in order of appearance. Ids that point at people can be resolved on the
    intra by anyone with a token, so they are replaced like logins."""

    def __init__(self, base):
        self.base = base
        self.map = {}

    def __call__(self, old):
        if old is None:
            return None
        if old not in self.map:
            self.map[old] = self.base + len(self.map) + 1
        return self.map[old]


SCALE_TEAM_IDS = Ids(9000000)
TEAM_IDS = Ids(8000000)
SLOT_IDS = Ids(7000000)


class People:
    """Consistent id/login renumbering across every file."""

    def __init__(self):
        self.by_id = {}
        self.by_login = {}

    def add(self, uid, login):
        if uid in self.by_id:
            return self.by_id[uid]
        n = len(self.by_id) + 1
        new = {"id": 100000 + n, "login": "user%02d" % n, "n": n}
        self.by_id[uid] = new
        if login:
            self.by_login[login] = new
        return new

    def ref(self, obj):
        """A {id, login, url} user reference, renumbered."""
        new = self.add(obj["id"], obj.get("login"))
        return {"id": new["id"], "login": new["login"], "url": BASE + "/v2/users/" + new["login"]}


def scrub_scale_team(st, people, full=True):
    """The scale_team object as /v2/users/{id}/scale_teams returns it (full)
    or as embedded in a slot chunk (summary: no scale/team)."""
    out = {
        "id": SCALE_TEAM_IDS(st["id"]),
        "scale_id": st.get("scale_id"),
        "comment": "(redacted)" if st.get("comment") else st.get("comment"),
        "created_at": st.get("created_at"),
        "updated_at": st.get("updated_at"),
        "feedback": "(redacted)" if st.get("feedback") else st.get("feedback"),
        "final_mark": st.get("final_mark"),
        "flag": st.get("flag"),
        "begin_at": st.get("begin_at"),
        "correcteds": visibility(st.get("correcteds"), people, many=True),
        "corrector": visibility(st.get("corrector"), people),
        "truant": visibility(st.get("truant"), people),
        "filled_at": st.get("filled_at"),
        "questions_with_answers": [],
    }
    if not full:
        return out
    out["feedbacks"] = []
    scale = st.get("scale") or {}
    out["scale"] = {
        "id": scale.get("id"),
        "evaluation_id": scale.get("evaluation_id"),
        "name": scale.get("name"),
        "is_primary": scale.get("is_primary"),
        "comment": "",
        "introduction_md": "",
        "disclaimer_md": "",
        "guidelines_md": "",
        "created_at": scale.get("created_at"),
        "correction_number": scale.get("correction_number"),
        "duration": scale.get("duration"),
        "manual_subscription": scale.get("manual_subscription"),
        "languages": (scale.get("languages") or [])[:1],
        "flags": (scale.get("flags") or [])[:3],
        "free": scale.get("free"),
    }
    if "team" not in st:
        # upcoming, seen by the corrector: the intra omits the team entirely
        return out
    team = st.get("team") or {}
    users = []
    leader = None
    for u in team.get("users") or []:
        ref = people.ref(u)
        users.append({**ref, "leader": u.get("leader"), "occurrence": u.get("occurrence"),
                      "validated": u.get("validated"), "projects_user_id": None})
        if u.get("leader"):
            leader = ref["login"]
    if leader is None and users:
        leader = users[0]["login"]
    team_id = TEAM_IDS(team.get("id"))
    out["team"] = {
        "id": team_id,
        "name": ("%s's group" % leader) if leader else team.get("name"),
        "url": BASE + "/v2/teams/%s" % team_id,
        "final_mark": team.get("final_mark"),
        "project_id": team.get("project_id"),
        "created_at": team.get("created_at"),
        "updated_at": team.get("updated_at"),
        "status": team.get("status"),
        "terminating_at": team.get("terminating_at"),
        "users": users,
        "locked?": team.get("locked?"),
        "validated?": team.get("validated?"),
        "closed?": team.get("closed?"),
        "repo_url": "",
        "repo_uuid": "",
        "locked_at": team.get("locked_at"),
        "closed_at": team.get("closed_at"),
        "project_session_id": None,
        "project_gitlab_path": "",
    }
    return out


def visibility(v, people, many=False):
    """corrector/correcteds/truant: object, list, "invisible", null or {}."""
    if v is None or isinstance(v, str):
        return v
    if many:
        return [people.ref(u) for u in v]
    if isinstance(v, dict) and not v:
        return {}
    return people.ref(v)


def scrub_user_full(u, people):
    """A full user object (as in /v2/me and slots[].user) reduced to decoys."""
    new = people.add(u["id"], u.get("login"))
    n = new["n"]
    return {
        "id": new["id"],
        "email": "user%02d@example.com" % n,
        "login": new["login"],
        "first_name": "User",
        "last_name": "%02d" % n,
        "usual_full_name": "User %02d" % n,
        "usual_first_name": None,
        "url": BASE + "/v2/users/" + new["login"],
        "phone": "hidden",
        "displayname": "User %02d" % n,
        "kind": u.get("kind"),
        "image": {
            "link": "https://cdn.example.com/users/%s.jpg" % new["login"],
            "versions": {k: "https://cdn.example.com/users/%s/%s.jpg" % (k, new["login"])
                         for k in ("large", "medium", "small", "micro")},
        },
        "staff?": u.get("staff?"),
        "correction_point": 0,
        "pool_month": None,
        "pool_year": None,
        "location": None,
        "wallet": 0,
        "anonymize_date": None,
        "data_erasure_date": None,
        "created_at": None,
        "updated_at": None,
        "alumnized_at": None,
        "alumni?": u.get("alumni?"),
        "active?": u.get("active?"),
    }


def scrub_me(me, people):
    out = scrub_user_full(me, people)
    out["groups"] = []
    out["cursus_users"] = [{
        "id": None,
        "begin_at": None,
        "end_at": None,
        "grade": None,
        "level": 0,
        "cursus_id": cu.get("cursus_id"),
        "cursus": cu.get("cursus"),
    } for cu in me.get("cursus_users") or []]
    out["projects_users"] = [{
        "id": None,
        "occurrence": 0,
        "final_mark": None,
        "status": pu.get("status"),
        "validated?": None,
        "current_team_id": None,
        "project": pu.get("project"),
        "cursus_ids": pu.get("cursus_ids"),
        "marked": False,
    } for pu in (me.get("projects_users") or [])[:12]]
    out["languages_users"] = []
    out["achievements"] = []
    out["titles"] = []
    out["titles_users"] = []
    out["partnerships"] = []
    out["patroned"] = []
    out["patroning"] = []
    out["expertises_users"] = []
    out["roles"] = []
    out["campus"] = [{
        "id": c.get("id"),
        "name": c.get("name"),
        "time_zone": c.get("time_zone"),
        "language": c.get("language"),
        "users_count": 0,
        "vogsphere_id": c.get("vogsphere_id"),
        "country": c.get("country"),
        "address": "",
        "zip": "",
        "city": c.get("city"),
        "website": c.get("website"),
        "facebook": "",
        "twitter": "",
        "active": c.get("active"),
        "public": c.get("public"),
        "email_extension": c.get("email_extension"),
        "default_hidden_phone": c.get("default_hidden_phone"),
    } for c in me.get("campus") or []]
    out["campus_users"] = [{
        "id": None,
        "user_id": out["id"],
        "campus_id": cu.get("campus_id"),
        "is_primary": cu.get("is_primary"),
        "created_at": cu.get("created_at"),
        "updated_at": cu.get("updated_at"),
    } for cu in me.get("campus_users") or []]
    return out


def scrub_slot(s, people):
    st = s.get("scale_team")
    if isinstance(st, dict):
        st = scrub_scale_team(st, people, full=False)
    return {
        "id": SLOT_IDS(s["id"]),
        "begin_at": s.get("begin_at"),
        "end_at": s.get("end_at"),
        "scale_team": st,
        "user": scrub_user_full(s["user"], people) if isinstance(s.get("user"), dict) else s.get("user"),
    }


def collect_logins(obj, acc):
    if isinstance(obj, dict):
        if isinstance(obj.get("login"), str):
            acc.add(obj["login"])
        for v in obj.values():
            collect_logins(v, acc)
    elif isinstance(obj, list):
        for v in obj:
            collect_logins(v, acc)


def main(src, dst):
    raw = os.path.join(src, "raw")
    with open(os.path.join(raw, "me.json")) as f:
        me = json.load(f)
    with open(os.path.join(raw, "users_scale_teams.json")) as f:
        teams = json.load(f)
    with open(os.path.join(raw, "slots_plain.json")) as f:
        slots = json.load(f)
    future = []
    if os.path.exists(os.path.join(raw, "scale_teams_future.json")):
        with open(os.path.join(raw, "scale_teams_future.json")) as f:
            future = json.load(f)

    people = People()
    people.add(me["id"], me.get("login"))  # the fixture user is always user01

    out_me = scrub_me(me, people)
    out_teams = [scrub_scale_team(t, people) for t in teams]
    out_future = [scrub_scale_team(t, people) for t in future]  # ids continue after out_teams

    booked = [s for s in slots if isinstance(s.get("scale_team"), dict)]
    free = sorted((s for s in slots if s.get("scale_team") is None), key=lambda s: s["begin_at"])[-60:]
    out_slots = [scrub_slot(s, people) for s in sorted(booked + free, key=lambda s: s["begin_at"])]

    known = {}
    for pu in me.get("projects_users") or []:
        p = pu.get("project") or {}
        if p.get("id"):
            known[p["id"]] = {"id": p["id"], "name": p["name"], "slug": p["slug"]}
    for t in teams:
        pid = (t.get("team") or {}).get("project_id")
        if pid and pid not in known:
            known[pid] = {"id": pid, "name": "Project %d" % pid, "slug": "project-%d" % pid}
    out_projects = [known[k] for k in sorted(known)]

    originals = set()
    for obj in (me, teams, slots, future):
        collect_logins(obj, originals)
    originals.discard("")
    rendered = json.dumps([out_me, out_teams, out_slots, out_projects, out_future])
    leaked = sorted(l for l in originals if l in rendered)
    if leaked:
        sys.exit("refusing to write: original logins still present: %s" % ", ".join(leaked))

    os.makedirs(dst, exist_ok=True)
    files = [("me.json", out_me), ("scale_teams.json", out_teams),
             ("slots.json", out_slots), ("projects.json", out_projects)]
    if future:
        files.append(("scale_teams_future.json", out_future))
    for name, obj in files:
        with open(os.path.join(dst, name), "w") as f:
            json.dump(obj, f, indent=1, ensure_ascii=False)
            f.write("\n")
    print("people replaced: %d; scale_teams: %d (+%d upcoming); slots: %d (%d booked); projects: %d"
          % (len(people.by_id), len(out_teams), len(out_future), len(out_slots), len(booked), len(out_projects)))


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    main(sys.argv[1], sys.argv[2])

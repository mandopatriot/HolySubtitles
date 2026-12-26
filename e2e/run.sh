#!/bin/bash
# End-to-end check of Whisper Subtitles against a real HolyArrs, with a stub
# Whisper server (e2e/stub.py) and a generated clip. Nothing here talks to a
# real Whisper server.
#
# The plugin's episode threshold is set to 101, so the saved subtitle is checked whatever its score.
#
# At the end the Library folder is made look-only and a Sync is asked for, to see that the plugin still knows
# HolyArrs's refusal by its text (syncRefusals in internal/plugin/holyarrs.go).
#
# The steps: start HolyArrs and the stub on a private network, adopt one episode, install the plugin
# built from this repo as a developer plugin, point it at the stub in check-only mode, save a subtitle from
# a subtitle site, and check that the plugin's event check finds the stub's shift (SHIFT seconds minus the
# plugin's 0.17 s word lead) and that nothing was synced.
#
# Needs docker, ffmpeg, ffprobe, python3, curl and go. It uses no outside service: e2e/fakes.py stands in
# for HolyArrs's metadata server and a subtitle site (HolyArrs's lab site, HOLYARRS_FLAGS=lab), and the
# containers run on an internal Docker network with no way out, so a pass proves nothing was reached.
# ONLINE=1 uses the real metadata server (each run signs up a new install) and Gestdown instead.
#
# Settings (environment):
#   IMAGE  the HolyArrs image (default: the 1.4.12 release by digest)
#   WORK   a scratch folder, removed at the end (default: a new temp folder)
#   PORT   the host port for HolyArrs, on 127.0.0.1 (default 6268)
#   NAME   the prefix for containers and the network (default ws-e2e)
#   CLIP   an existing video to use instead of the generated one; its name must be the episode's
#   KEEP   1 keeps the containers and WORK for a look afterwards
#   ONLINE 1 uses the real metadata server and Gestdown (see above). It needs a real show of about 36
#          minutes an episode: SHOW ("Name (Year)"), TMDB (tmdb:ID) and EPNAME (episode 4 of season 1)
# Exit codes: 0 pass, 1 fail, 2 skipped (ONLINE=1 only) because HolyArrs's metadata server asked a new
# install to wait (registration_limit; it pauses lookups for a while, so back-to-back runs hit it).
#
#   SHIFT  the stub's shift in seconds (default 1.2); any other value must make the check FAIL, which
#          tests the test
set -euo pipefail
IMAGE=${IMAGE:-holyarrs/holyarrs:1.4.12@sha256:fb4b750efd50dbe01359d6505f7106176d36dfb0c48535262869e1fd0355bc82}
PORT=${PORT:-6268}
NAME=${NAME:-ws-e2e}
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(dirname "$HERE")
WORK=${WORK:-$(mktemp -d)}
SHIFT=${SHIFT:-1.2}
WANT_MS=1030 # 1.2 s minus the plugin's 170 ms word lead
TOL_MS=100
if [ "${ONLINE:-0}" = 1 ]; then
	: "${SHOW:?}" "${TMDB:?}" "${EPNAME:?}" # a real show, see ONLINE above
	EP=${EP:-"$SHOW - S01E04 - $EPNAME [WEBRip-1080p][AAC 5.1][x265]-GRP.mkv"}
else
	SHOW="Night Ferry (2023)" # e2e/fakes.py's
	TMDB=tmdb:900077
	EPNAME=Undertow
	EP="$SHOW - S01E04 - $EPNAME [WEBRip-1080p][AAC 5.1][x265]-GRP.mkv"
fi
LEN=2146 # the episode's length in seconds, so a subtitle for it fits

B=http://127.0.0.1:$PORT
LIB=$WORK/lib
DIR="$LIB/shows/$SHOW/Season 01"
fails=0

say() { printf '%s %s\n' "$(date +%T)" "$*"; }
ok() { say "PASS $*"; }
bad() { say "FAIL $*"; fails=$((fails + 1)); }
# skip_if_limited: ends the run as skipped when the metadata server asked this install to wait.
skip_if_limited() {
	local l
	l=$(grep -m1 'registration_limit' <<<"$(logs)" || true)
	[ -z "$l" ] && return 0
	say "SKIP ${l#*metadata: }"
	exit 2
}
cleanup() {
	local rc=$?
	if [ "${KEEP:-0}" != 1 ]; then
		docker rm -f "$NAME-holyarrs" "$NAME-stub" "$NAME-fakes" >/dev/null 2>&1 || true
		docker network rm "$NAME" >/dev/null 2>&1 || true
		# HolyArrs runs as PUID 1000; on a runner with another uid, leave the removal to a container.
		rm -rf "$WORK" 2>/dev/null || docker run --rm -v "$WORK:/w" python:3.12-slim sh -c 'rm -rf /w/*' >/dev/null 2>&1 || true
	else
		say "kept: containers $NAME-holyarrs and $NAME-stub, folder $WORK"
	fi
	exit $rc
}
trap cleanup EXIT

# h METHOD PATH [BODY]: calls HolyArrs as the owner; prints the body, then the status on its own line.
h() {
	local args=(-s -b "$WORK/jar" -c "$WORK/jar" -X "$1" "$B$2" -H "X-CSRF-Token: $CSRF" -w '\n%{http_code}\n')
	[ $# -ge 3 ] && args+=(-H 'Content-Type: application/json' -d "$3")
	curl "${args[@]}"
}
# code: the status line h printed; body: the rest.
code() { tail -n1; }
body() { sed '$d'; }
logs() { docker logs "$NAME-holyarrs" 2>&1; }
until_log() { # until_log SECONDS PATTERN
	local end=$((SECONDS + $1))
	until grep -qE "$2" <<<"$(logs)"; do
		[ $SECONDS -ge $end ] && return 1
		sleep 2
	done
}

mkdir -p "$DIR" "$WORK/config/plugins/_dev/whisper-subtitles" "$WORK/stub"

say "clip"
if [ -n "${CLIP:-}" ]; then
	cp "$CLIP" "$DIR/$EP"
else
	# Pink noise, so every audio packet is different and the stub can place each window; a 64x36 picture
	# at one frame a second. The words come from the subtitle HolyArrs saves, not from the sound.
	ffmpeg -nostdin -v error -threads 1 -f lavfi -i "anoisesrc=d=$LEN:c=pink:a=0.2:r=48000" \
		-f lavfi -i "color=c=black:s=64x36:r=1:d=$LEN" -map 1:v -map 0:a -c:v libx264 -preset ultrafast \
		-c:a aac -b:a 32k -ac 2 -metadata:s:a:0 language=eng "$DIR/$EP"
fi
ffprobe -v error -select_streams a:0 -show_entries packet=pts_time,size,pos -of csv=p=0 "$DIR/$EP" >"$WORK/stub/packets.csv"
cp "$HERE/stub.py" "$HERE/fakes.py" "$WORK/stub/"
say "clip $(du -h "$DIR/$EP" | cut -f1), $(wc -l <"$WORK/stub/packets.csv") audio packets"

say "plugin build"
(cd "$REPO" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK/config/plugins/_dev/whisper-subtitles/plugin" .)
cp "$REPO/holyarrs-plugin.json" "$WORK/config/plugins/_dev/whisper-subtitles/"

say "containers"
OFF=1
[ "${ONLINE:-0}" = 1 ] && OFF=0
env=()
if [ "$OFF" = 1 ]; then
	docker network create --internal "$NAME" >/dev/null
	docker run -d --name "$NAME-fakes" --network "$NAME" --network-alias fakes.lan --memory 128m --cpus 0.25 \
		--user "$(id -u):$(id -g)" -v "$WORK/stub:/s:ro" python:3.12-slim python -u /s/fakes.py 9200 >/dev/null
	# HolyArrs's own switches for its test fakes; the update checks have nothing to reach. Plain HTTP to
	# the metadata server must name a literal private address, not a host name.
	fip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NAME\").IPAddress}}" "$NAME-fakes")
	env=(-e "HOLYARRS_METADATA_URL=http://$fip:9200" -e HOLYARRS_METADATA_SERVICE_ALLOW_LOCAL=true
		-e "HOLYARRS_TMDB_URL=http://$fip:9200" -e HOLYARRS_FLAGS=lab -e HOLYARRS_UPDATE_CHECK=off
		-e HOLYARRS_ADDON_UPDATES=off)
else
	docker network create "$NAME" >/dev/null
fi
docker run -d --name "$NAME-stub" --network "$NAME" --network-alias holywhisper.lan --memory 256m --cpus 0.5 \
	--user "$(id -u):$(id -g)" -v "$WORK/stub:/s:ro" -v "$LIB:/media:ro" python:3.12-slim \
	python -u /s/stub.py 9100 "/media/shows/$SHOW/Season 01/$EP" /s/packets.csv "$SHIFT" >/dev/null
docker run -d --name "$NAME-holyarrs" --network "$NAME" --memory 1g --memory-swap 1g --cpus 1 \
	-e PUID="$(id -u)" -e PGID="$(id -g)" -e TZ=UTC "${env[@]}" -v "$WORK/config:/config" -v "$LIB:/data" \
	-p "127.0.0.1:$PORT:6262" "$IMAGE" >/dev/null
if [ "$OFF" = 1 ]; then
	# An internal network publishes no ports: reach HolyArrs at its address there.
	B=http://$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NAME\").IPAddress}}" "$NAME-holyarrs"):6262
fi
end=$((SECONDS + 120))
until [ "$(curl -s -o /dev/null -w '%{http_code}' "$B/api/v1/auth/state")" = 200 ]; do
	[ $SECONDS -ge $end ] && { bad "HolyArrs did not answer"; exit 1; }
	sleep 2
done
end=$((SECONDS + 60))
until grep -q indexed <<<"$(docker logs "$NAME-stub" 2>&1)"; do
	[ $SECONDS -ge $end ] && { bad "the stub did not start"; exit 1; }
	sleep 1
done
sleep 2 # the metadata server's answer to the new install
skip_if_limited
ok "$(logs | grep -oE 'holyarrs [0-9][^:]*' | head -1) and the stub are up"

say "owner and library"
umask 077
pw=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
curl -s -c "$WORK/jar" -b "$WORK/jar" -X POST "$B/api/v1/auth/setup" -H 'Content-Type: application/json' \
	-d "{\"name\":\"e2e\",\"password\":\"$pw\"}" -o "$WORK/setup.json"
CSRF=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["csrf"])' "$WORK/setup.json")
[ "$(h POST /api/v1/library-folders '{"path":"/data/shows","kind":"show","label":"Shows"}' | code)" = 201 ] || { bad "library folder"; exit 1; }
# The scan is a dry run that lists the folder; adopt only once it is done.
job=$(h POST /api/v1/library-folders/1/scan | body | python3 -c 'import json,sys;print(json.load(sys.stdin)["job_id"])')
end=$((SECONDS + 120))
until grep -q '"State":"done"' <<<"$(h GET "/api/v1/jobs/$job")"; do
	[ $SECONDS -ge $end ] && { bad "the folder scan did not finish: $(h GET "/api/v1/jobs/$job" | head -c 300)"; exit 1; }
	sleep 2
done
r=$(h POST /api/v1/library-folders/1/adopt "{\"folders\":[{\"folder\":\"$SHOW\",\"id\":\"$TMDB\",\"seasons\":\"have\"}],\"follow\":false}")
[ "$(code <<<"$r")" = 202 ] || { bad "adopt: $r"; exit 1; }
end=$((SECONDS + 180))
until grep -qF "$EPNAME" <<<"$(h GET /api/v1/titles/1/episodes)"; do
	[ $SECONDS -ge $end ] && { skip_if_limited; bad "the episode was not adopted: $(h GET /api/v1/titles/1/episodes | head -c 300)"; exit 1; }
	sleep 3
done
ok "adopted $SHOW, with S01E04 $EPNAME"

say "plugin"
h PUT /api/v1/plugins/dev-mode '{"on":true}' >/dev/null
r=$(h POST /api/v1/plugins/whisper-subtitles/dev-install '{"folders":{"shows":"/data/shows"}}')
[ "$(code <<<"$r")" = 200 ] || { bad "dev install: $r"; exit 1; }
h PUT /api/v1/plugins/whisper-subtitles/owner-hosts '{"hosts":["holywhisper.lan:9100"]}' >/dev/null
r=$(h PUT /api/v1/plugins/whisper-subtitles/settings \
	'{"values":{"asr_url":"http://holywhisper.lan:9100","transcribe":"false","check_only":"true","sync":"true","threshold_episodes":"101"}}')
[ "$(code <<<"$r")" = 200 ] || { bad "settings: $r"; exit 1; }
if until_log 60 'holywhisper.lan:9100 is ready'; then
	ok "$(logs | grep -oE 'whisper-subtitles started \(build [^)]+\)' | tail -1), settings saved, stub ready"
else
	bad "the plugin did not reach the stub"
	logs | grep 'plugin whisper' | grep -v plugin-hooks | tail -5
	exit 1
fi

say "subtitle"
if [ "$OFF" = 1 ]; then
	SITE_ADD='{"kind":"fake","name":"E2E site","url":"http://fakes.lan:9200","allow_local_network":true}'
else
	SITE_ADD='{"kind":"gestdown"}'
fi
r=$(h POST /api/v1/subtitle-sites "$SITE_ADD")
[ "$(code <<<"$r")" = 201 ] || { bad "subtitle site: $r"; exit 1; }
h PUT /api/v1/titles/1/subtitle-wish '{"languages":[{"language":"en","hearing_impaired":"normal","forced":false}]}' >/dev/null
h POST /api/v1/files/1/subtitles/choices '{"language":"en","hearing_impaired":false,"forced":false}' | body >"$WORK/choices.json"
# The top English non-HI choice from a site other than the plugin's own; prints its site and key.
IFS=$'\t' read -r site key < <(python3 - "$WORK/choices.json" <<'EOF'
import json, sys
d = json.load(open(sys.argv[1]))
cs = [c for o in d.get("outcomes", []) for c in o.get("choices", []) if not c["hearing_impaired"] and "Whisper" not in c["site"]]
cs.sort(key=lambda c: -c["score"]["total"])
print(json.dumps(cs[0]["site"]) + "\t" + cs[0]["key"] if cs else '""\t""')
EOF
) || true
[ -n "${key:-}" ] && [ "$key" != '""' ] || { bad "no English subtitle offered: $(head -c 300 "$WORK/choices.json")"; exit 1; }
r=$(h POST /api/v1/files/1/subtitles/choose "{\"site\":$site,\"key\":\"$key\"}")
[ "$(code <<<"$r")" = 200 ] || { bad "choose: $r"; exit 1; }
ok "saved subtitle $key from $site"

say "event check"
if until_log 300 'plugin whisper-subtitles: subtitle [0-9]+ .*(would send|left alone|failed)'; then
	line=$(logs | grep -E 'plugin whisper-subtitles: subtitle [0-9]+ .*(would send|left alone|failed)' | tail -1)
	got=$(grep -oE '"offset_ms":-?[0-9]+' <<<"$line" | cut -d: -f2 || true)
	agree=$(grep -oE 'agreeing [0-9]+' <<<"$line" | cut -d' ' -f2 || true)
	if [ -n "$got" ] && [ "$got" -ge $((WANT_MS - TOL_MS)) ] && [ "$got" -le $((WANT_MS + TOL_MS)) ] && [ "${agree:-0}" -ge 6 ]; then
		ok "check only would send $got ms (want $WANT_MS ± $TOL_MS), $agree windows agreeing"
	else
		bad "event check: ${line#*: }"
	fi
else
	bad "no event check result in 300 s"
	logs | grep 'plugin whisper' | grep -v plugin-hooks | tail -5
fi

say "log"
n=$(logs | grep -cE 'subtitles/[0-9]+/sync' || true)
if [ "$n" = 0 ]; then ok "0 sync calls in check-only mode"; else bad "$n sync calls in check-only mode"; fi
p=$(logs | grep -ciE 'panic|fatal' || true)
if [ "$p" = 0 ]; then ok "no panics"; else bad "$p panic lines"; fi
say "stub answered $(docker logs "$NAME-stub" 2>&1 | grep -c 'window ') windows"

say "refusal"
# HolyArrs answers 400 to a Sync it refuses and also when its own disk fails. The plugin tells them apart by
# the text: one it doesn't know is tried again. After the log check above, since this is a sync call too.
known=$(grep -oP '^var syncRefusals = \[\]string\{\K[^}]+' "$REPO/internal/plugin/holyarrs.go" | grep -oP '"[^"]+"' | tr -d '"' || true)
sub=$(h GET /api/v1/titles/1/subtitles | body | python3 -c 'import json, sys
print(next((s["ID"] for f in json.load(sys.stdin)["files"] for s in f["subtitles"] if s["place"] == "beside" and s["state"] == "present"), ""))' || true)
r=$(h PUT /api/v1/library-folders/1 '{"look_only":true}')
if [ -z "$known" ]; then
	bad "no syncRefusals found in holyarrs.go"
elif [ -z "$sub" ]; then
	bad "no saved subtitle to ask a Sync for"
elif [ "$(code <<<"$r")" != 200 ]; then
	bad "making the folder look-only: $r"
else
	r=$(h POST "/api/v1/subtitles/$sub/sync" '{"offset_ms":1000}')
	if [ "$(code <<<"$r")" = 400 ] && grep -qF "$known" <<<"$(body <<<"$r")"; then
		ok "a Sync in a look-only folder is refused with a text the plugin knows"
	else
		bad "a Sync in a look-only folder: $r; the plugin would try it again unless syncRefusals has a part of this text"
	fi
fi

if [ $fails = 0 ]; then say "e2e PASS"; else say "e2e FAIL ($fails)"; exit 1; fi

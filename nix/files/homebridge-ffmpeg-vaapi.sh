# shellcheck shell=bash
# videoProcessor of homebridge-unifi-protect (modules/nixos/services/homebridge.nix).
#
# The plugin (homebridge-plugin-utils) only accelerates on macOS, Intel QSV
# and the Raspberry Pi. Anywhere else, like the 780M on islandfox, it
# transcodes HKSV recordings (always) and transcoded livestreams with libx264.
# This turns exactly those commands into VA-API ones: decode, scale and encode
# on the GPU. Everything else (probes, snapshots, transmuxed livestreams) and
# anything it doesn't recognize runs unchanged, in software, except that
# RTSPS inputs skip certificate verification (below).
#
# What it rewrites (FfmpegOptions.defaultVideoEncoderOptions):
#   -codec:v libx264 -preset veryfast -profile:v <baseline|main|high>
#   -level:v <3.1|3.2|4.0> -filter:v "fps=<n>, scale=-2:min(ih\, <h>):…"
#   -crf 20 | -b:v <rate>

ffmpeg=@ffmpeg@
device=@device@

software() {
	exec "${ffmpeg}" "$@"
}

# Protect serves RTSPS (e.g. the doorbells' package cameras) with a
# self-signed certificate (CN=unifi.local). This ffmpeg verifies peers by
# default; the plugin's own (8.0) didn't
fixed=()
prev=""
for arg in "$@"; do
	if [[ "${prev}" == -i && "${arg}" == rtsps://* ]]; then
		unset 'fixed[-1]'
		fixed+=(-tls_verify 0 -i)
	fi
	fixed+=("${arg}")
	prev="${arg}"
done
set -- "${fixed[@]}"

if [[ " $* " != *" libx264 "* || ! -r "${device}" || ! -w "${device}" ]]; then
	software "$@"
fi

# Decode the first input (the video; audio may come in a second) on the GPU
hwdec=(-hwaccel vaapi -hwaccel_device "${device}" -hwaccel_output_format vaapi)

args=("$@")
out=()
decoding=0
maxrate=""
for ((i = 0; i < ${#args[@]}; i++)); do
	arg="${args[i]}"
	val="${args[i + 1]:-}"
	case "${arg}" in
	-i)
		if [[ "${decoding}" == 0 ]]; then
			out+=("${hwdec[@]}")
			decoding=1
		fi
		out+=(-i "${val}")
		i=$((i + 1))
		;;
	-codec:v | -c:v | -vcodec)
		[[ "${val}" == libx264 ]] && val=h264_vaapi
		out+=("${arg}" "${val}")
		i=$((i + 1))
		;;
	-preset)
		i=$((i + 1))
		;;
	-profile:v)
		case "${val}" in
		baseline) val=constrained_baseline ;;
		main | high) ;;
		*) software "$@" ;;
		esac
		out+=(-profile:v "${val}")
		i=$((i + 1))
		;;
	-level:v)
		case "${val}" in
		3.1 | 3.2) ;;
		4.0) val=4 ;;
		*) software "$@" ;;
		esac
		out+=(-level:v "${val}")
		i=$((i + 1))
		;;
	-crf)
		# No VA-API equivalent: target the cap HomeKit allows (the plugin puts
		# -maxrate first)
		[[ -n "${maxrate}" ]] || software "$@"
		out+=(-b:v "${maxrate}")
		i=$((i + 1))
		;;
	-maxrate)
		maxrate="${val}"
		out+=("${arg}" "${val}")
		i=$((i + 1))
		;;
	-filter:v | -vf)
		# Filters are joined by ", "; the scale expression escapes its own as "\, "
		split="${val//\\, /$'\x01'}"
		filters=()
		scaled=0
		while [[ -n "${split}" ]]; do
			filter="${split%%, *}"
			if [[ "${filter}" == "${split}" ]]; then split=""; else split="${split#*, }"; fi
			if [[ "${filter}" =~ ^fps=[0-9.]+$ ]]; then
				filters+=("${filter}")
			elif [[ "${filter}" =~ ^scale=-2:min\(ih$'\x01'([0-9]+)\)(:in_range=auto:out_range=auto)?$ ]]; then
				filters+=("scale_vaapi=w=-2:h=min(ih\\, ${BASH_REMATCH[1]}):format=nv12")
				scaled=1
			else
				software "$@"
			fi
		done
		# 8-bit 4:2:0 for the encoder, whatever the camera sends
		[[ "${scaled}" == 1 ]] || filters+=("scale_vaapi=format=nv12")
		joined="$(printf '%s, ' "${filters[@]}")"
		out+=(-filter:v "${joined%, }")
		i=$((i + 1))
		;;
	*)
		out+=("${arg}")
		;;
	esac
done

[[ "${decoding}" == 1 ]] || software "$@"

exec "${ffmpeg}" "${out[@]}"

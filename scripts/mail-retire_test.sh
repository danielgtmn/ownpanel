#!/usr/bin/env bash
# Tests for retiring the mail service of versions with e-mail: retire_mail
# (install.sh) and after_install_mail (update.sh), with systemctl faked and
# a temporary folder as the units directory. Run: scripts/mail-retire_test.sh
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
fails=0
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The functions under test, taken from the scripts as they are.
eval "$(sed -n '/^retire_mail() {/,/^}/p' install.sh)"
eval "$(sed -n '/^after_install_mail() {/,/^}/p' update.sh)"
eval "$(sed -n '/^rollback_mail() {/,/^}/p' update.sh)"
declare -F retire_mail >/dev/null || { echo "FAIL  retire_mail not found in install.sh"; exit 1; }
declare -F after_install_mail >/dev/null || { echo "FAIL  after_install_mail not found in update.sh"; exit 1; }
declare -F rollback_mail >/dev/null || { echo "FAIL  rollback_mail not found in update.sh"; exit 1; }

MAIL_UNIT=ownpanel-mail.service
calls="$work/calls"
systemctl() { echo "$*" >> "$calls"; }

check() { # check <description> <condition...>
  local what=$1
  shift
  if "$@"; then echo "ok    $what"; else echo "FAIL  $what"; fails=$((fails + 1)); fi
}

# setup <with .previous>: a units directory with the mail unit, enabled.
setup() {
  UNITS="$work/units.$RANDOM"
  mkdir -p "$UNITS/multi-user.target.wants"
  echo "[Service]" > "$UNITS/$MAIL_UNIT"
  ln -s "$UNITS/$MAIL_UNIT" "$UNITS/multi-user.target.wants/$MAIL_UNIT"
  [ "$1" = 1 ] && cp "$UNITS/$MAIL_UNIT" "$UNITS/$MAIL_UNIT.previous"
  : > "$calls"
  mail_retired=0
}

# A release without e-mail, installed outside an update: disabled, removed.
setup 0
src="$work/new"; mkdir -p "$src/deploy"
cp deploy/ownpanel-mail.service "$src/deploy/"
after_install_mail "$src"
check "new release: unit removed" test ! -e "$UNITS/$MAIL_UNIT"
check "new release: disabled" grep -q "disable --now $MAIL_UNIT" "$calls"
check "new release: notice due" test "$mail_retired" = 1

# During an update (.previous kept): stopped and removed, the boot link
# stays for a rollback by an older updater, and the next run drops it.
setup 1
retire_mail
check "update: unit removed" test ! -e "$UNITS/$MAIL_UNIT"
check "update: only stopped" grep -q "stop $MAIL_UNIT" "$calls"
check "update: boot link kept" test -L "$UNITS/multi-user.target.wants/$MAIL_UNIT"
rm -f "$UNITS/$MAIL_UNIT.previous"
retire_mail
check "next run: dangling link removed" test ! -L "$UNITS/multi-user.target.wants/$MAIL_UNIT"

# A downgrade to a release that still has e-mail: its installer set up the
# mail service, and the updater of the newer version leaves it alone.
setup 1
old="$work/old"; mkdir -p "$old/deploy"
printf '[Service]\nExecStart=/usr/local/sbin/ownpaneld mail\n' > "$old/deploy/$MAIL_UNIT"
after_install_mail "$old"
check "downgrade: unit kept" test -f "$UNITS/$MAIL_UNIT"
check "downgrade: boot link kept" test -e "$UNITS/multi-user.target.wants/$MAIL_UNIT"
check "downgrade: systemctl not called" test ! -s "$calls"
check "downgrade: no notice" test "$mail_retired" = 0

# A failed downgrade from a version without e-mail: the older release
# installed its mail unit, but the version rolled back to had none (no
# .previous), so the rollback removes it instead of enabling it next to a
# binary without "mail".
setup 0
rollback_mail
check "failed downgrade: mail unit removed" test ! -e "$UNITS/$MAIL_UNIT"
check "failed downgrade: disabled" grep -q "disable --now ownpanel-mail" "$calls"

# A failed update from a version with e-mail: its unit came back from
# .previous and stays for the rollback to start.
setup 1
rollback_mail
check "failed update: mail unit kept" test -f "$UNITS/$MAIL_UNIT"
check "failed update: systemctl not called" test ! -s "$calls"

# A release without even the placeholder counts as one without e-mail.
setup 0
bare="$work/bare"; mkdir -p "$bare/deploy"
after_install_mail "$bare"
check "no placeholder: unit removed" test ! -e "$UNITS/$MAIL_UNIT"

# The placeholder this repository ships never looks like a service.
check "placeholder has no ExecStart" bash -c "! grep -q '^ExecStart=' deploy/$MAIL_UNIT"

# Without a mail unit nothing happens.
setup 0
rm -f "$UNITS/$MAIL_UNIT" "$UNITS/multi-user.target.wants/$MAIL_UNIT"
retire_mail
check "no unit: nothing done" test ! -s "$calls"
check "no unit: no notice" test "$mail_retired" = 0

[ "$fails" = 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"

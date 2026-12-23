-- What the firewall changed for Docker outside its own files, so that it can
-- take back that and nothing else. The one row is there only while a column is
-- not at its default. pinned says that the line in /etc/docker/daemon.json that
-- keeps Docker on iptables is Darkpanel's, and pin_created that Darkpanel made
-- the file for it. routed_before is UFW's default for routed traffic before the
-- integration changed it to deny.
CREATE TABLE firewall_docker_host (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    pinned        INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0, 1)),
    pin_created   INTEGER NOT NULL DEFAULT 0 CHECK (pin_created IN (0, 1)),
    routed_before TEXT NOT NULL DEFAULT '' CHECK (routed_before IN ('', 'allow'))
) STRICT;

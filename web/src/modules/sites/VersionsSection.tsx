import { Button } from "@ui-sdk/react/button";
import { confirm } from "@ui-sdk/react/alert-dialog";
import { toast } from "@ui-sdk/react/toast";
import { useEffect, useState } from "react";
import { errorMessage, isNotFound } from "../../shared/api/index.ts";
import { settingsHref } from "../../shared/routing/index.ts";
import { useMutation, wentThrough } from "../../shared/query/index.ts";
import { useSession } from "../../shared/session/index.ts";
import { Section, StatusBadge } from "../../shared/ui/index.ts";
import { getAppLog, type AppLogLine } from "./app.ts";
import { shortDigest, siteImage } from "./appImage.ts";
import { OutputLines } from "./AppSection.tsx";
import { makeLive } from "./api.ts";
import {
  formatReleaseDate,
  isApp,
  releasePhrase,
  releaseTimestamp,
  siteVersions,
  versionState,
} from "./releases.ts";
import { isOtherKind, otherKindNote } from "./siteKind.ts";
import type { Site } from "./types.ts";

type VersionsSectionProps = {
  site: Site;
};

function NoPreviewAddresses() {
  const { isAdmin } = useSession();
  return isAdmin ? (
    <p className="muted">
      To open a version before it goes live, set a domain for preview addresses
      in{" "}
      <a className="inline-link" href={settingsHref("sites")}>
        Settings
      </a>
      .
    </p>
  ) : (
    <p className="muted">
      To open a version before it goes live, an administrator has to set a
      domain for preview addresses.
    </p>
  );
}

type FailedOutputState =
  | { kind: "loading" }
  | { kind: "lines"; lines: AppLogLine[] }
  | { kind: "note"; text: string };

/** What a version that didn't start printed last, kept for a while after it was stopped. */
function FailedOutput({
  site,
  version,
  label,
}: {
  site: string;
  version: string;
  label: string;
}) {
  const [state, setState] = useState<FailedOutputState>({ kind: "loading" });

  useEffect(() => {
    let closed = false;
    getAppLog(site, version)
      .then(
        (log) =>
          !closed &&
          setState(
            log.lines.length > 0
              ? { kind: "lines", lines: log.lines }
              : { kind: "note", text: "It printed nothing." },
          ),
      )
      .catch(
        (error: unknown) =>
          !closed &&
          setState({
            kind: "note",
            text: isNotFound(error)
              ? "What it printed is no longer kept. It is kept only for the last version that didn't start."
              : `Couldn't load what it printed: ${errorMessage(error)}`,
          }),
      );
    return () => {
      closed = true;
    };
  }, [site, version]);

  return (
    <div className="version-output">
      {state.kind === "lines" ? (
        <pre
          className="run-log-text app-log-text"
          tabIndex={0}
          aria-label={`What the version from ${label} printed`}
        >
          <OutputLines lines={state.lines} />
        </pre>
      ) : (
        <p className="muted">
          {state.kind === "loading" ? "Loading what it printed…" : state.text}
        </p>
      )}
    </div>
  );
}

function otherKindState(version: { kind?: "static" | "app" }) {
  return {
    text: version.kind === "app" ? "App" : "Files",
    tone: "neutral" as const,
  };
}

export function VersionsSection({ site }: VersionsSectionProps) {
  const versions = siteVersions(site);
  const app = isApp(site);
  const wait = site.app?.health_timeout_seconds ?? 60;
  const [output, setOutput] = useState<string | null>(null);
  const switchVersion = useMutation({
    mutationFn: (release: string) => makeLive(site.name, release),
    meta: { errorToast: true },
  });

  async function switchTo(release: string) {
    const label = formatReleaseDate(release);
    const yes = await confirm({
      title: "Make this version live?",
      description: app
        ? `The version from ${label} starts first. Visitors are moved to it once it answers, which can take up to ${wait} seconds. If it doesn't answer, the live version stays.`
        : `Visitors will see the version published on ${label}.`,
      confirmLabel: "Make live",
      cancelLabel: "Cancel",
    });
    if (!yes) return;
    if (await wentThrough(switchVersion.mutateAsync(release)))
      toast.success(`The version from ${label} is live.`);
  }

  return (
    <Section
      title="Versions"
      description={
        app
          ? "Every build becomes a version; earlier ones are kept so you can go back."
          : "Every publish becomes a version; earlier ones are kept so you can go back."
      }
    >
      {versions.length === 0 ? (
        <p className="muted">
          {!app
            ? "Nothing published yet. Upload files or link a repository to create the first version."
            : siteImage(site)
              ? "No version yet. Fetching the image makes the first one; every time it is fetched again becomes a new version."
              : "Nothing built yet. Once the source is linked, every change you push becomes a version."}
        </p>
      ) : (
        <>
          <ul className="version-list" aria-label="Versions">
            {versions.map((version) => {
              const label = formatReleaseDate(version.id);
              const other = isOtherKind(site, version);
              const state =
                other && !version.live
                  ? otherKindState(version)
                  : versionState(version);
              const failed =
                app &&
                !other &&
                !version.live &&
                version.app?.state === "failed";
              return (
                <li
                  key={version.id}
                  className="version-row"
                  data-live={version.live ? "" : undefined}
                >
                  <div className="version-main">
                    <time dateTime={releaseTimestamp(version.id)}>{label}</time>
                    <StatusBadge tone={state.tone}>{state.text}</StatusBadge>
                    {!version.live &&
                    version.app?.state === "failed" &&
                    version.app.message ? (
                      <span className="muted">{version.app.message}</span>
                    ) : null}
                    {other ? (
                      <span className="muted">
                        {otherKindNote(site, version.live)}
                      </span>
                    ) : null}
                    {!other && version.app?.image_gone ? (
                      <span className="muted">
                        Removed to make room for newer versions. Build it again
                        to make it live.
                      </span>
                    ) : null}
                    {version.app?.from_digest ? (
                      <span className="muted" title={version.app.from_digest}>
                        {version.app.from} ·{" "}
                        <code>{shortDigest(version.app.from_digest)}</code>
                      </span>
                    ) : null}
                    {version.restored_from ? (
                      <span className="muted">
                        Restored from a backup:{" "}
                        {releasePhrase(version.restored_from)}
                      </span>
                    ) : null}
                  </div>
                  <div className="version-actions">
                    {version.preview_url && !version.app?.image_gone ? (
                      <a
                        className="inline-link"
                        href={version.preview_url}
                        target="_blank"
                        rel="noreferrer noopener"
                      >
                        Open preview
                        <span className="visually-hidden">
                          {" "}
                          of the version from {label} (opens in a new tab)
                        </span>
                      </a>
                    ) : null}
                    {failed ? (
                      <Button
                        aria-expanded={output === version.id}
                        onClick={() =>
                          setOutput(output === version.id ? null : version.id)
                        }
                      >
                        {output === version.id ? "Hide output" : "Show output"}
                        <span className="visually-hidden">
                          {" "}
                          of the version from {label}
                        </span>
                      </Button>
                    ) : null}
                    {version.live || version.app?.image_gone || other ? null : (
                      <Button
                        pendingAnnouncement="Switching version"
                        onClick={() => switchTo(version.id)}
                      >
                        Make live
                        <span className="visually-hidden">
                          {" "}
                          (version from {label})
                        </span>
                      </Button>
                    )}
                  </div>
                  {failed && output === version.id ? (
                    <FailedOutput
                      site={site.name}
                      version={version.id}
                      label={label}
                    />
                  ) : null}
                </li>
              );
            })}
          </ul>
          {site.preview_addresses ? (
            <p className="muted">
              Anyone with a preview link can open that version, so share it only
              with people who should see it.
            </p>
          ) : (
            <NoPreviewAddresses />
          )}
        </>
      )}
    </Section>
  );
}

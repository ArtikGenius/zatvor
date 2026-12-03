import { t } from "../i18n";
import type { Snapshot } from "../store";
import notice from "../../../NOTICE?raw";

const NET = ["sub", "latency", "check", "geo", "xray"] as const;

/** About: versions, licences (the NOTICE file) and what Zatvor sends to the network. */
export function About({ snap }: { snap: Snapshot }) {
  const info = snap.info;
  return (
    <>
      <div class="page-head">
        <h1>{t("nav.about")}</h1>
      </div>
      <dl class="facts" id="about-facts">
        <dt>{t("about.version")}</dt>
        <dd>{info?.version || t("about.unknown")}</dd>
        <dt>{t("about.xray")}</dt>
        <dd>{info?.xrayVersion || t("about.unknown")}</dd>
      </dl>
      <section class="group" id="about-net">
        <h2>{t("about.net.title")}</h2>
        <p class="text2">{t("about.net.lead")}</p>
        <ul class="net-list">
          {NET.map((k) => (
            <li key={k} class="text2">
              {t(`about.net.${k}`)}
            </li>
          ))}
        </ul>
        <p class="muted">{t("about.net.more")}</p>
      </section>
      <section class="group" id="about-licence">
        <h2>{t("about.licence")}</h2>
        <p class="text2">{t("about.licence.text")}</p>
        <details>
          <summary>{t("about.licence.show")}</summary>
          <pre class="notice" tabindex={0}>
            {notice}
          </pre>
        </details>
      </section>
    </>
  );
}

import { Component, type ComponentChildren } from "preact";
import { t } from "../i18n";

/**
 * Keeps one section's failure inside that section: without it an exception
 * while rendering left the whole right side empty, and it stayed empty when
 * the user picked another section (stage 2 acceptance). The Shell keys it by
 * section, so picking another section starts clean.
 */
export class SectionBoundary extends Component<
  { children: ComponentChildren },
  { error?: string }
> {
  state: { error?: string } = {};

  componentDidCatch(e: unknown): void {
    console.error("panel section failed", e);
    this.setState({
      error: e instanceof Error ? `${e.name}: ${e.message}` : String(e),
    });
  }

  render() {
    if (this.state.error === undefined) return this.props.children;
    return (
      <section class="info warn-card" id="section-error" role="alert">
        <div>
          <div class="row-title">{t("panel.crash.title")}</div>
          <p class="muted">{t("panel.crash.text")}</p>
          <pre class="muted">{this.state.error}</pre>
        </div>
      </section>
    );
  }
}

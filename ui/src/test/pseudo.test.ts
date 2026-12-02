import { afterEach, describe, expect, it } from "vitest";
import { untranslatedText } from "./pseudo";

afterEach(() => {
  document.body.innerHTML = "";
});

describe("the untranslated text sweep", () => {
  it("passes messages, data and the punctuation of numbers", () => {
    document.body.innerHTML =
      "<p>[Ţóţáļ]: 12:30</p><p>Άλφα, Βήτα</p><button aria-label='[Ĵóóbš]'>K</button>";
    expect(untranslatedText()).toEqual([]);
  });

  it("passes code and what's marked as the same in every language", () => {
    document.body.innerHTML =
      "<p><code>racksail theme validate</code></p><kbd>Ctrl</kbd>" +
      "<span translate='no'>CNAME</span>" +
      "<label>[Ðóɱááíñ] <input translate='no' placeholder='example.com'></label>";
    expect(untranslatedText()).toEqual([]);
  });

  it("passes a dash that stands for a value there isn't", () => {
    document.body.innerHTML =
      "<dl><dt>[Ŝííźéé]</dt><dd>—</dd><dt>[Ļáášţ]</dt><dd>–</dd></dl>" +
      "<form><select aria-hidden='true'><option>ED25519</option></select></form>";
    expect(untranslatedText()).toEqual([]);
  });

  it("finds words and punctuation that join two messages", () => {
    document.body.innerHTML =
      "<p><span>[Ĵóóbš]</span>, <span>[2 ŕúúññíñĝ]</span></p>" +
      "<button aria-label='[Ĵóóbš]: [2 ŕúúññíñĝ]'></button>" +
      "<p>[Ďóññé] · [Šííţéš]</p><p>Saved</p><p><span>[Ă]</span> — <span>[Ɓ]</span></p>";
    expect(untranslatedText()).toEqual([
      '"," joins two messages in <p>',
      '"·" joins two messages in <p>',
      'text "·" in <p>',
      'text "Saved" in <p>',
      'text "—" in <p>',
      '"—" joins two messages in <p>',
      `aria-label="[Ĵóóbš]: [2 ŕúúññíñĝ]" on <button>`,
    ]);
  });

  it("passes what the browser formats, all of the text or of a stretch between messages", () => {
    document.body.innerHTML =
      "<p>1 byte</p><p>Άλφα[, ]1 byte[, ]</p><p>[Šíżé]: 1 byte</p><p>1 byte free</p>";
    expect(untranslatedText(document.body, ["1 byte"])).toEqual([
      'text ": 1 byte" in <p>',
      'text "1 byte free" in <p>',
    ]);
  });

  it("passes values marked as not to translate, and only those", () => {
    document.body.innerHTML =
      "<p>[Ţýþéš] <span translate='no'>AAAA</span></p>" +
      "<input translate='no' placeholder='example.com'>" +
      "<p translate='yes'>MX</p><select><option>TXT</option></select>";
    expect(untranslatedText()).toEqual(['text "MX" in <p>', 'text "TXT" in <option>']);
  });

  it("checks the options of a select hidden for autofill but for the values they show", () => {
    document.body.innerHTML =
      "<button role='combobox'><span translate='no'>RSASHA256</span></button>" +
      "<select aria-hidden='true'>" +
      "<option value='default'>[Ďéƒåûļţ]</option>" +
      "<option value='rsasha256'>RSASHA256</option>" +
      "<option value='ed25519'>ED25519</option>" +
      "<option value='bdi'>Ed25519 keys</option>" +
      "<option value='afterwards'>Later</option>" +
      "</select>" +
      "<div role='option'><span translate='no'>Ed25519 keys</span></div>";
    expect(untranslatedText()).toEqual(['text "Later" in <option>']);
  });

  it("passes the browser's names of units only as all of a select's choice", () => {
    document.body.innerHTML =
      "<button role='combobox'><span>hr</span></button>" +
      "<div role='option'>day</div>" +
      "<select aria-hidden='true'><option value='1'>day</option></select>" +
      "<div role='option'>[Éṽééŕý] day</div>" +
      "<p>day</p><label>[Ŵááíţ] hour</label>";
    expect(untranslatedText(document.body, [], "en-XA", ["hr", "day", "hour"])).toEqual([
      'text "day" in <div>',
      'text "day" in <p>',
      'text "hour" in <label>',
    ]);
  });
});

import { useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { m } from "./ids";

/** The bytes of a passphrase or key file in base64, as a pool's secret keeps them. */
export function keySecret(bytes: Uint8Array): string {
  let text = "";
  for (const b of bytes) {
    text += String.fromCharCode(b);
  }
  return btoa(text);
}

/**
 * Asks for the key encrypted disks open with: a passphrase, or a key file
 * in its place. It reports the key's bytes, or null while there is none.
 */
export function KeyFields({ onChange }: { onChange: (key: Uint8Array | null) => void }) {
  const intl = useIntl();
  const [passphrase, setPassphrase] = useState("");
  const [file, setFile] = useState<Uint8Array | null>(null);
  useEffect(() => {
    onChange(file ?? (passphrase === "" ? null : new TextEncoder().encode(passphrase)));
  }, [file, passphrase, onChange]);
  return (
    <>
      <Field
        label={intl.formatMessage(m("storage.import.key"))}
        description={intl.formatMessage(m("storage.import.keyHelp"))}
        check={
          file === null && passphrase === ""
            ? intl.formatMessage(m("storage.import.keyMissing"))
            : undefined
        }
      >
        <Input
          type="password"
          autoComplete="off"
          value={passphrase}
          disabled={file !== null}
          onChange={(e) => setPassphrase(e.target.value)}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("storage.import.keyFile"))}
        description={intl.formatMessage(m("storage.import.keyFileHelp"))}
      >
        <Input
          type="file"
          onChange={(e) => {
            const chosen = e.target.files?.[0];
            if (!chosen) {
              setFile(null);
              return;
            }
            void chosen.arrayBuffer().then((buf) => setFile(new Uint8Array(buf)));
          }}
        />
      </Field>
    </>
  );
}

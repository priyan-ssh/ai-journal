import { useState } from "react";
import { TextField } from "./ui";

/** Two fields for choosing a passphrase. Reports the value once both match and are long enough. */
export function usePassphraseChoice(min: number) {
  const [pass, setPass] = useState("");
  const [again, setAgain] = useState("");
  const [show, setShow] = useState(false);
  const length = [...pass.normalize("NFKC")].length;
  let problem: string | null = null;
  if (length < min) problem = `Use at least ${min} characters.`;
  else if (pass !== again) problem = "The two passphrases do not match.";
  const reset = () => {
    setPass("");
    setAgain("");
  };
  return { pass, again, setPass, setAgain, show, setShow, problem, length, reset };
}

type Choice = ReturnType<typeof usePassphraseChoice>;

export function NewPassphraseFields({ choice, min, label = "Passphrase" }: { choice: Choice; min: number; label?: string }) {
  const type = choice.show ? "text" : "password";
  return (
    <>
      <TextField
        label={label}
        type={type}
        name="new-passphrase"
        autoComplete="new-password"
        value={choice.pass}
        onChange={(e) => choice.setPass(e.target.value)}
        hint={`At least ${min} characters. Spaces count. A few random words works well.`}
        required
      />
      <TextField
        label="Type it again"
        type={type}
        name="new-passphrase-again"
        autoComplete="new-password"
        value={choice.again}
        onChange={(e) => choice.setAgain(e.target.value)}
        required
      />
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={choice.show} onChange={(e) => choice.setShow(e.target.checked)} />
        Show what I type
      </label>
    </>
  );
}

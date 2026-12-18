/// <reference types="vite-plus/test/globals" />
import { fireEvent, render, screen } from "@testing-library/react";
import { ModuleConfigForm } from "./module-config-form";

const mutate = vi.fn();
vi.mock("./use-modules", () => ({
  useSaveModuleConfig: () => ({ mutate, reset: vi.fn(), isPending: false, error: null }),
}));
beforeEach(() => {
  mutate.mockClear();
});

it("sends only changed relative settings and keeps enum value types and literal dotted keys", () => {
  const schema = JSON.stringify({
    type: "object",
    properties: { "runtime.count": { enum: [1, 2] }, enabled: { type: "boolean" } },
  });
  render(
    <ModuleConfigForm
      moduleId="builder"
      schema={schema}
      settings={{ "runtime.count": 1, enabled: false }}
      onChanged={vi.fn()}
    />,
  );
  fireEvent.change(screen.getByRole("combobox", { name: "runtime.count" }), {
    target: { value: "2" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
  expect(mutate).toHaveBeenCalledTimes(1);
  expect(mutate.mock.calls[0]?.[0]).toEqual({ "runtime.count": 2 });
});

it("does not submit invalid JSON or overwrite a newer evaluated setting with a stale draft", () => {
  const onChanged = vi.fn();
  const { rerender } = render(
    <ModuleConfigForm moduleId="builder" settings={{ mode: "auto" }} onChanged={onChanged} />,
  );
  const input = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Module settings JSON" });
  const save = screen.getByRole<HTMLButtonElement>("button", { name: "Save Changes" });
  fireEvent.change(input, { target: { value: "[" } });
  expect(screen.getByRole("alert")).toBeTruthy();
  expect(save.disabled).toBe(true);
  fireEvent.change(input, { target: { value: '{"mode":"debug"}' } });
  expect(save.disabled).toBe(false);
  rerender(
    <ModuleConfigForm moduleId="builder" settings={{ mode: "release" }} onChanged={onChanged} />,
  );
  expect(screen.getByRole("alert").textContent).toContain("Settings changed in the project");
  expect(save.disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Discard draft" }));
  expect(JSON.parse(input.value)).toEqual({ mode: "release" });
  expect(mutate).not.toHaveBeenCalled();
});

const bunConfigSchema = JSON.stringify({
  type: "object",
  description:
    "Workspace Bun installer and packaging defaults. Nix-only cache options (package, bunDeps, fetchBunDeps) are configured in Nix.",
  additionalProperties: false,
  properties: {
    install: {
      type: "object",
      title: "Workspace Install",
      description: "Automatic workspace dependency installation settings.",
      additionalProperties: false,
      properties: {
        enable: {
          type: "boolean",
          title: "Install on shell entry & stack update",
          description:
            "Install workspace dependencies on stack update and on shell entry when the lockfile or Bun version changes.",
          default: true,
        },
      },
    },
    bunInstallFlags: {
      title: "Bun Install Flags",
      description:
        "Replaces all default 'bun install' arguments. Set to null to use platform defaults, or [] to pass no flags.",
      default: null,
      anyOf: [{ type: "array", items: { type: "string" } }, { type: "null" }],
    },
  },
});

it("validates and submits bun workspace settings patches including array, empty array, and null", () => {
  const { rerender } = render(
    <ModuleConfigForm
      moduleId="bun"
      schema={bunConfigSchema}
      settings={{ install: { enable: true }, bunInstallFlags: null }}
      onChanged={vi.fn()}
    />,
  );

  const installInput = screen.getByRole<HTMLTextAreaElement>("textbox", {
    name: "Workspace Install",
  });
  const flagsInput = screen.getByRole<HTMLTextAreaElement>("textbox", {
    name: "Bun Install Flags",
  });
  const save = screen.getByRole<HTMLButtonElement>("button", { name: "Save Changes" });

  // 1. Submit { install: { enable: false } }
  fireEvent.change(installInput, { target: { value: '{"enable": false}' } });
  fireEvent.click(save);
  expect(mutate).toHaveBeenCalledTimes(1);
  expect(mutate.mock.calls[0]?.[0]).toEqual({ install: { enable: false } });
  fireEvent.click(screen.getByRole("button", { name: "Discard draft" }));
  mutate.mockClear();

  // 2. Submit { bunInstallFlags: ["--linker=isolated", "--offline"] }
  fireEvent.change(flagsInput, { target: { value: '["--linker=isolated", "--offline"]' } });
  fireEvent.click(save);
  expect(mutate).toHaveBeenCalledTimes(1);
  expect(mutate.mock.calls[0]?.[0]).toEqual({
    bunInstallFlags: ["--linker=isolated", "--offline"],
  });
  fireEvent.click(screen.getByRole("button", { name: "Discard draft" }));
  mutate.mockClear();

  // 3. Submit { bunInstallFlags: [] }
  fireEvent.change(flagsInput, { target: { value: "[]" } });
  fireEvent.click(save);
  expect(mutate).toHaveBeenCalledTimes(1);
  expect(mutate.mock.calls[0]?.[0]).toEqual({ bunInstallFlags: [] });
  fireEvent.click(screen.getByRole("button", { name: "Discard draft" }));
  mutate.mockClear();

  // 4. Submit { bunInstallFlags: null } from non-null initial setting
  rerender(
    <ModuleConfigForm
      moduleId="bun"
      schema={bunConfigSchema}
      settings={{ install: { enable: true }, bunInstallFlags: ["--offline"] }}
      onChanged={vi.fn()}
    />,
  );
  fireEvent.change(flagsInput, { target: { value: "null" } });
  fireEvent.click(save);
  expect(mutate).toHaveBeenCalledTimes(1);
  expect(mutate.mock.calls[0]?.[0]).toEqual({ bunInstallFlags: null });
  fireEvent.click(screen.getByRole("button", { name: "Discard draft" }));
  mutate.mockClear();

  // 5. Reject invalid bunInstallFlags: [123] without calling mutate
  fireEvent.change(flagsInput, { target: { value: "[123]" } });
  expect(screen.getByRole("alert")).toBeTruthy();
  expect(save.disabled).toBe(true);
  fireEvent.click(save);
  expect(mutate).not.toHaveBeenCalled();
});

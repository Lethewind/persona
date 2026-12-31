import { Button, Progress, Text, View, Html, callback, mount, useLoadEffect, useFetch } from "@persona/extension/ui";

// Deliberately invalid fixtures. The separate compiler runner requires every line to fail.
const invalidNullableTime: import("@persona/extension/wire").AssistantEntryNullableTime = 123;
const invalidNullableBool: import("@persona/extension/wire").AssistantEntryNullableBool = "yes";
const dom = <div />;
const unknown = <UnknownNative key="unknown" />;
const wrongText = <Text key="text" text={42} />;
const missingKey = <Text text="fixture" />;
const unknownProp = <Text key="text" text="fixture" arbitrary={true} />;
const rawCallback = <Button key="button" title="fixture" action={() => {}} />;
const missingAction = <Button key="button" title="fixture" />;
const clientStyle = <Button key="button" title="fixture" action={{ id: "native" }} style={{ color: "red" }} />;
const widgetProgressStyle = <Progress key="progress" label="fixture" ratio={0.5} style="ring" />;
const assistantPages = <View key="root" pages={{}} />;
const assistantViewCounts = <View key="root" counts={[]} />;
const assistantViewEntryCount = <View key="root" entry_count={1} />;
const assistantViewNeedsLook = <View key="root" needs_look={true} />;
const assistantAction = <Button key="button" title="fixture" action={{ id: "native", reply: "fixture" }} />;
const openAction = <Button key="button" title="fixture" action={{ id: "native", open: "https://example.com" }} />;
const callbackSet = callback(() => {}, { set: {} });
const callbackUpload = callback(() => {}, { upload: true });
const missingParser = callback<number>(value => value, {});
const missingAuthorization = mount(<View key="root" />, {});
const invalidLoadEffect = useLoadEffect(() => 42, []);
const invalidSnapshotMode = useFetch("https://example.com/data", { snapshot: "always" });
const invalidCancellationCapability: import("@persona/extension/wire").InitializeResult = { protocol: 1, id: "example", version: "1", ui_page_cancellation: 2 };
void [dom, unknown, wrongText, missingKey, unknownProp, rawCallback, missingAction, clientStyle, widgetProgressStyle, assistantPages, assistantViewCounts, assistantViewEntryCount, assistantViewNeedsLook, assistantAction, openAction, callbackSet, callbackUpload, missingParser, missingAuthorization, invalidLoadEffect, invalidSnapshotMode, invalidCancellationCapability, Html];

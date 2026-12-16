import { api } from "./api";
import { runtimeSocketURL } from "./client-context.mjs";
import workletURL from "./audio-worklet.js?url&no-inline";
import { AudioOutput as BaseAudioOutput } from "./audio-output-controller.mjs";

export class AudioOutput extends BaseAudioOutput {
  constructor(onState, onError) {
    super(onState, onError, { api, socketURL: runtimeSocketURL, workletURL });
  }
}
